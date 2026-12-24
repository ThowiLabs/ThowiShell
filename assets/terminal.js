/* ThowiShell · Terminal persistente con pestanas (xterm.js + SSE/POST)
   Cada pestana es una sesion del servidor con id estable: recargar,
   cerrar el navegador o reiniciar ThowiShell reengancha la misma
   shell y su comando, sin duplicar pestanas ni procesos. La salida
   lleva offset absoluto; al reconectar se pide solo lo que falta. La
   entrada va encolada con secuencia y se reenvia sin duplicar.
   Una pestana puede dividirse en dos paneles (solo escritorio):
   al dividir se elige una sesion existente o una terminal nueva;
   cada panel es su propia sesion persistente con nombre unico y la
   division con su proporcion vive en el servidor. La dividida se
   ve como GRUPO tipo Windows 11: una sola pestana con icono de
   division y ambos nombres («Terminal 1 | Terminal 2»). La X de
   un panel quita el grupo y devuelve ambas como pestanas, sin
   matar nada; la X de la pestana grupo cierra el grupo completo,
   con confirmacion que nombra ambas sesiones y sus procesos.
   Cerrar permanente de una simple es su X o matar desde Sesiones. En
   movil una pestana dividida se ve de un panel a la vez, con boton
   para cambiar.
   Atajos: Ctrl+Shift+T nueva, Ctrl+Tab / Ctrl+Shift+Tab cambiar,
   Alt+1..9 ir a una pestana, F2 renombrar, Ctrl+Shift+W cerrar,
   Alt+Shift+V dividir lado a lado, Alt+Shift+H dividir arriba/abajo,
   Ctrl+Shift+O cambiar de panel (el navegador puede reservarse
   algunos). */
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
    if (window.crypto && crypto.getRandomValues) crypto.getRandomValues(a);
    else a.forEach(function (_, i) { a[i] = Math.random() * 256; });
    return Array.prototype.map.call(a, function (b) {
      return ('0' + b.toString(16)).slice(-2);
    }).join('');
  }
  function esc(s) {
    return String(s == null ? '' : s).replace(/[&<>"']/g, function (c) {
      return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
    });
  }
  var ICON = {
    plus: '<svg viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg>',
    x: '<svg viewBox="0 0 24 24"><path d="M6 6l12 12M18 6L6 18"/></svg>',
    lista: '<svg viewBox="0 0 24 24"><path d="M8 6h13M8 12h13M8 18h13M3.5 6h.01M3.5 12h.01M3.5 18h.01"/></svg>',
    lapiz: '<svg viewBox="0 0 24 24"><path d="M17 3a2.8 2.8 0 1 1 4 4L7.5 20.5 2 22l1.5-5.5Z"/></svg>',
    basura: '<svg viewBox="0 0 24 24"><path d="M3 6h18M8 6V4h8v2M6 6l1 15h10l1-15"/></svg>',
    abrir: '<svg viewBox="0 0 24 24"><path d="m4 17 6-5-6-5"/><path d="M12 19h8"/></svg>',
    divV: '<svg viewBox="0 0 24 24"><rect x="3" y="4" width="18" height="16" rx="2"/><path d="M12 4v16"/></svg>',
    divH: '<svg viewBox="0 0 24 24"><rect x="3" y="4" width="18" height="16" rx="2"/><path d="M3 12h18"/></svg>',
    copiar: '<svg viewBox="0 0 24 24"><rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V6a2 2 0 0 1 2-2h9"/></svg>',
    palomita: '<svg viewBox="0 0 24 24"><path d="m4 12.5 5 5L20 6.5"/></svg>',
    cambiar: '<svg viewBox="0 0 24 24"><path d="M7 4 3 8l4 4"/><path d="M3 8h14"/><path d="m17 12 4 4-4 4"/><path d="M21 16H7"/></svg>'
  };

  function mount(el, opts) {
    opts = opts || {};
    var base = (opts.base || '/terminal').replace(/\/$/, '');
    var csrf = opts.csrf || '';

    /* Cliente y pestana activa en localStorage (estable entre
       recargas y cierres); las pestanas mismas viven en el servidor. */
    var cliente = null;
    try { cliente = localStorage.getItem('thowishell-term-cliente'); } catch (e) {}
    if (!cliente) {
      cliente = randId();
      try { localStorage.setItem('thowishell-term-cliente', cliente); } catch (e) {}
    }
    function seqDe(id) {
      try { return parseInt(localStorage.getItem('thowishell-term-seq:' + id), 10) || 0; }
      catch (e) { return 0; }
    }
    function guardaSeq(tab) {
      try { localStorage.setItem('thowishell-term-seq:' + tab.id, String(tab.seq)); } catch (e) {}
    }

    el.innerHTML =
      '<div class="term-tabs" role="tablist" aria-label="Pestanas de terminal">' +
      '<div class="term-tabs-scroll"></div>' +
      '<button class="icon-btn term-tab-btn" type="button" data-accion="nueva" ' +
      'title="Nueva pestana (Ctrl+Shift+T)" aria-label="Nueva pestana">' + ICON.plus + '</button>' +
      '<button class="icon-btn term-tab-btn term-solo-escritorio" type="button" data-accion="dividir-v" ' +
      'title="Dividir lado a lado (Alt+Shift+V)" aria-label="Dividir lado a lado">' + ICON.divV + '</button>' +
      '<button class="icon-btn term-tab-btn term-solo-escritorio" type="button" data-accion="dividir-h" ' +
      'title="Dividir arriba y abajo (Alt+Shift+H)" aria-label="Dividir arriba y abajo">' + ICON.divH + '</button>' +
      '<button class="btn ghost small term-quitar-grupo" type="button" ' +
      'data-accion="quitar-grupo" hidden ' +
      'title="Quitar grupo (las terminales quedan como pestañas)" ' +
      'aria-label="Quitar grupo (las terminales quedan como pestañas)">' +
      '<span>Quitar grupo</span></button>' +
      '<button class="icon-btn term-tab-btn" type="button" data-accion="copiar" ' +
      'title="Copiar salida" aria-label="Copiar salida">' + ICON.copiar + '</button>' +
      '<button class="icon-btn term-tab-btn" type="button" data-accion="sesiones" ' +
      'title="Sesiones" aria-label="Sesiones">' + ICON.lista + '</button></div>' +
      '<div class="term-panes"></div>';
    var tabsScroll = el.querySelector('.term-tabs-scroll');
    var panes = el.querySelector('.term-panes');
    var quitarGrupoBtn = el.querySelector('[data-accion="quitar-grupo"]');

    var tabs = [];        // pestanas (grupos de 1 o 2 paneles), en orden visual
    var activa = null;    // pestana activa; activa.panelActivo = sesion enfocada

    function esMovil() {
      return window.matchMedia && window.matchMedia('(max-width: 760px)').matches;
    }
    function panelActivo() { return activa ? activa.panelActivo : null; }
    function visible(tab) {
      return tab.grupoObj === activa && (!esMovil() || activa.panelActivo === tab);
    }
    function fitVisibles() {
      if (!activa) return;
      activa.paneles.forEach(function (p) { if (visible(p)) { p.fit(); p.sendResize(); } });
    }

    function post(path, body) {
      return fetch(base + path, {
        method: 'POST', credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json', 'X-CSRF-TOKEN': csrf },
        body: JSON.stringify(body || {})
      });
    }
    function get(path) {
      return fetch(base + path, { credentials: 'same-origin' });
    }

    /* ---------- Dialogos Material (confirmar, renombrar, sesiones) */
    function dialogo(titulo, cuerpoHTML, accionesHTML) {
      var back = document.createElement('div');
      back.className = 'backdrop open';
      back.setAttribute('role', 'dialog');
      back.setAttribute('aria-modal', 'true');
      back.setAttribute('aria-label', titulo);
      back.innerHTML = '<div class="dialog term-dialog"><div class="dialog-head"><h3>' +
        esc(titulo) + '</h3><button class="icon-btn" type="button" data-cerrar ' +
        'aria-label="Cerrar">' + ICON.x + '</button></div>' + cuerpoHTML +
        '<div class="dialog-actions">' + accionesHTML + '</div></div>';
      document.body.appendChild(back);
      function cerrar() {
        back.remove();
        document.removeEventListener('keydown', onKey, true);
      }
      function onKey(e) {
        if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); cerrar(); }
      }
      document.addEventListener('keydown', onKey, true);
      back.addEventListener('click', function (e) {
        if (e.target === back || e.target.closest('[data-cerrar]')) cerrar();
      });
      return { back: back, cerrar: cerrar };
    }
    function confirmar(titulo, texto, etiqueta) {
      return new Promise(function (resolve) {
        var d = dialogo(titulo, '<p class="confirm-text">' + esc(texto) + '</p>',
          '<button class="btn text" type="button" data-cerrar>Cancelar</button>' +
          '<button class="btn danger" type="button" data-ok>' + esc(etiqueta) + '</button>');
        d.back.querySelector('[data-ok]').addEventListener('click', function () {
          d.cerrar(); resolve(true);
        });
        d.back.querySelector('[data-cerrar]').addEventListener('click', function () {
          resolve(false);
        });
        d.back.querySelector('.dialog-actions [data-cerrar]').focus();
      });
    }
    /* Renombrar: en un grupo se ofrece cual panel, con el enfocado
       preseleccionado; el servidor deja el nombre unico. El «|» es
       el separador del grupo, no va en un nombre. */
    function renombrar(g) {
      var ordenados = panelesOrdenados(g);
      var tab = (g.panelActivo && ordenados.indexOf(g.panelActivo) >= 0)
        ? g.panelActivo : ordenados[0];
      if (!tab) return;
      var grupo = ordenados.length > 1;
      var selector = grupo
        ? '<div class="term-renombrar-paneles" role="radiogroup" ' +
          'aria-label="Panel a renombrar">' + ordenados.map(function (p) {
            return '<button class="term-renombrar-panel" type="button" ' +
              'role="radio" data-panel="' + esc(p.id) + '" aria-checked="' +
              (p === tab ? 'true' : 'false') + '">' + esc(p.nombre) + '</button>';
          }).join('') + '</div>'
        : '';
      var d = dialogo(grupo ? 'Renombrar panel' : 'Renombrar pestana',
        selector +
        '<label>Nombre</label><input data-nombre maxlength="60" value="' + esc(tab.nombre) + '">',
        '<button class="btn text" type="button" data-cerrar>Cancelar</button>' +
        '<button class="btn" type="button" data-ok>Guardar</button>');
      var input = d.back.querySelector('[data-nombre]');
      function elige(p) {
        tab = p;
        input.value = p.nombre;
        d.back.querySelectorAll('[data-panel]').forEach(function (btn) {
          var elegido = btn.dataset.panel === p.id;
          btn.setAttribute('aria-checked', elegido ? 'true' : 'false');
          btn.classList.toggle('elegido', elegido);
        });
        input.focus(); input.select();
      }
      d.back.querySelectorAll('[data-panel]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var p = ordenados.find(function (x) { return x.id === btn.dataset.panel; });
          if (p) elige(p);
        });
      });
      elige(tab);
      function guardar() {
        var nombre = input.value.trim().replace(/\|/g, '/');
        if (!nombre) return;
        post('/sesiones/' + tab.id + '/renombrar', { nombre: nombre })
          .then(function (r) { return r.ok ? r.json() : null; })
          .then(function (info) {
            tab.nombre = (info && info.nombre) || nombre;
            pintaTab(tab.grupoObj);
          }).catch(function () {});
        d.cerrar();
        enfocarActiva();
      }
      d.back.querySelector('[data-ok]').addEventListener('click', guardar);
      input.addEventListener('keydown', function (e) {
        if (e.key === 'Enter') guardar();
      });
    }
    function haceCuanto(ts) {
      var seg = Math.max(0, Math.floor(Date.now() / 1000 - ts));
      if (seg < 60) return 'ahora';
      if (seg < 3600) return 'hace ' + Math.floor(seg / 60) + ' min';
      if (seg < 86400) return 'hace ' + Math.floor(seg / 3600) + ' h';
      return 'hace ' + Math.floor(seg / 86400) + ' d';
    }
    function estadoTexto(info) {
      if (info.estado === 'terminada') return 'Terminada';
      if (info.estado === 'restaurada') return 'Restaurada';
      return info.conectada ? 'Conectada' : 'Sin cliente';
    }
    function sesiones() {
      var d = dialogo('Sesiones',
        '<div class="term-sesiones"><p class="muted">Cargando…</p></div>' +
        '<p class="muted term-atajos">Ctrl+Shift+T nueva · Ctrl+Tab cambiar · ' +
        'Alt+1..9 ir · F2 renombrar · Ctrl+Shift+W cerrar · ' +
        'Alt+Shift+V/H dividir · Ctrl+Shift+O cambiar de panel</p>',
        '<button class="btn text" type="button" data-cerrar>Cerrar</button>');
      var caja = d.back.querySelector('.term-sesiones');
      function pinta() {
        get('/sesiones').then(function (r) { return r.json(); }).then(function (data) {
          if (!document.body.contains(d.back)) return;
          var lista = data.sesiones || [];
          if (!lista.length) {
            caja.innerHTML = '<p class="muted">Sin sesiones todavia.</p>';
            return;
          }
          caja.innerHTML = lista.map(function (info) {
            return '<div class="term-sesion" data-id="' + esc(info.id) + '">' +
              '<span class="term-dot" data-estado="' +
              (info.estado === 'terminada' ? 'cerrada' :
                info.conectada ? 'conectada' : 'sin-cliente') + '"></span>' +
              '<span class="term-sesion-datos"><strong>' + esc(info.nombre) + '</strong>' +
              '<small>' + esc(estadoTexto(info)) +
              (info.proceso ? ' · ' + esc(info.proceso) : '') +
              (info.efimera ? ' · efímera (atajo)' : '') +
              ' · desde ' + esc(new Date(info.creada * 1000).toLocaleString()) +
              ' · actividad ' + esc(haceCuanto(info.ultima_actividad)) + '</small></span>' +
              '<button class="icon-btn" type="button" data-abrir title="Abrir" aria-label="Abrir">' +
              ICON.abrir + '</button>' +
              '<button class="icon-btn" type="button" data-matar title="Matar sesion" aria-label="Matar sesion">' +
              ICON.basura + '</button></div>';
          }).join('');
          caja.querySelectorAll('[data-abrir]').forEach(function (btn) {
            btn.addEventListener('click', function () {
              var id = btn.closest('.term-sesion').dataset.id;
              var ses = buscaSesion(id);
              d.cerrar();
              if (ses) activar(ses.grupoObj, ses);
            });
          });
          caja.querySelectorAll('[data-matar]').forEach(function (btn) {
            btn.addEventListener('click', function () {
              var fila = btn.closest('.term-sesion');
              var info = lista.find(function (i) { return i.id === fila.dataset.id; });
              confirmar('Matar sesion',
                'Se matara la sesion «' + info.nombre + '»' +
                (info.ocupado ? ' y su proceso «' + info.proceso + '»' : '') +
                '. No se puede recuperar.', 'Matar').then(function (ok) {
                if (!ok) return;
                post('/sesiones/' + info.id + '/cerrar', {}).then(function () {
                  quitaSesion(info.id);
                  pinta();
                }).catch(function () {});
              });
            });
          });
        }).catch(function () {
          caja.innerHTML = '<p class="muted">No se pudo cargar la lista.</p>';
        });
      }
      pinta();
      var timer = setInterval(function () {
        if (!document.body.contains(d.back)) { clearInterval(timer); return; }
        pinta();
      }, 5000);
    }

    /* ---------- Pestanas y paneles ----------
       Una pestana (grupo) tiene 1 o 2 paneles; cada panel es una
       sesion persistente del servidor. La division y su proporcion
       viven en el servidor: recargar las conserva tal cual. */
    function buscaSesion(id) {
      for (var i = 0; i < tabs.length; i++) {
        var p = tabs[i].paneles.find(function (x) { return x.id === id; });
        if (p) return p;
      }
      return null;
    }
    function panelesOrdenados(g) {
      return g.paneles.slice().sort(function (a, b) { return a.panel - b.panel; });
    }
    function esGrupo(g) { return g.paneles.length > 1; }
    /* Nombre de la pestana: la simple, su nombre; el grupo, ambos
       paneles en orden («Terminal 1 | Terminal 2»), como en
       Windows 11. Nunca se ve como una terminal suelta. */
    function nombreGrupo(g) {
      var nombres = panelesOrdenados(g).map(function (p) { return p.nombre; });
      return nombres.length ? nombres.join(' | ') : 'Terminal';
    }
    function pintaTab(g) {
      var grupo = esGrupo(g);
      /* Cada nombre trunca por separado: ninguno tapa al otro. El
         enfocado va subrayado (es el que renombra F2 por defecto). */
      g.el.querySelector('.term-tab-nombre').innerHTML =
        panelesOrdenados(g).map(function (p, i) {
          return (i ? '<span class="term-tab-sep" aria-hidden="true">|</span>' : '') +
            '<span class="term-tab-parte' +
            (grupo && g.panelActivo === p ? ' enfocada' : '') + '">' +
            esc(p.nombre) + '</span>';
        }).join('') || '<span class="term-tab-parte">Terminal</span>';
      var icono = g.el.querySelector('.term-tab-grupo-icono');
      icono.hidden = !grupo;
      icono.innerHTML = g.division === 'h' ? ICON.divH : ICON.divV;
      g.el.classList.toggle('grupo', grupo);
      var dot = g.el.querySelector('.term-dot');
      var algunaViva = g.paneles.some(function (p) { return p.estado !== 'terminada'; });
      var algunaConectada = g.paneles.some(function (p) { return p.conectada; });
      dot.dataset.estado = !algunaViva ? 'cerrada' :
        algunaConectada ? 'conectada' : 'reconectando';
      /* Tooltip y aria con ambos nombres completos, aunque en la
         pestana se truncen. */
      g.el.title = grupo
        ? nombreGrupo(g) + '\nGrupo dividido: la X cierra ambas sesiones; ' +
          'la X de un panel quita el grupo sin cerrar nada'
        : nombreGrupo(g);
      g.el.setAttribute('aria-label',
        grupo ? 'Grupo: ' + nombreGrupo(g) : nombreGrupo(g));
      var x = g.el.querySelector('.term-tab-x');
      x.title = grupo ? 'Cerrar grupo' : 'Cerrar pestana';
      x.setAttribute('aria-label', x.title);
      g.el.classList.toggle('activa', g === activa);
      g.el.setAttribute('aria-selected', g === activa ? 'true' : 'false');
      g.pane.classList.toggle('activa', g === activa);
      g.paneles.forEach(function (p) {
        p.reiniciarBtn.hidden = p.estado !== 'terminada';
        p.pane.classList.toggle('enfocado',
          g === activa && g.panelActivo === p && g.paneles.length > 1);
        p.cerrarPanelBtn.hidden = g.paneles.length < 2;
      });
      aplicaDivision(g);
    }
    function pintaTodas() {
      tabs.forEach(pintaTab);
      /* Boton visible en la barra solo cuando la activa es grupo:
         un clic deshace sin cerrar ninguna y sin confirmacion. */
      quitarGrupoBtn.hidden = !(activa && esGrupo(activa));
      publicaTerminos();
    }
    function publicaTerminos() {
      var todas = [];
      tabs.forEach(function (g) { todas = todas.concat(g.paneles); });
      window.__thowiTerms = todas.map(function (t) { return t.api; });
      var pa = panelActivo();
      window.__thowiTerm = pa ? pa.api : null;
      if (window.__thowiPaintTheme) window.__thowiPaintTheme();
    }
    function enfocarActiva() { var pa = panelActivo(); if (pa) pa.term.focus(); }

    function activar(g, panel) {
      if (!g) return;
      activa = g;
      if (panel && g.paneles.indexOf(panel) >= 0) g.panelActivo = panel;
      if (!g.panelActivo || g.paneles.indexOf(g.panelActivo) < 0) {
        g.panelActivo = g.paneles[0];
      }
      try { localStorage.setItem('thowishell-term-activa', g.id); } catch (e) {}
      pintaTodas();
      /* El panel acaba de hacerse visible: medir en el siguiente
         frame, o xterm calcula mal el ancho de caracter. */
      requestAnimationFrame(function(){requestAnimationFrame(fitVisibles);});
      enfocarActiva();
      g.el.scrollIntoView({ block: 'nearest', inline: 'nearest' });
    }

    /* Aplica direccion y proporcion: flex-basis del panel 0, el
       divisor entre ambos y el panel 1 con el resto. En movil solo
       se ve el panel activo y aparece el boton de cambiar. */
    function aplicaDivision(g) {
      var dividida = g.paneles.length > 1;
      g.pane.classList.toggle('dividida', dividida);
      g.pane.classList.toggle('div-v', dividida && g.division !== 'h');
      g.pane.classList.toggle('div-h', dividida && g.division === 'h');
      g.divisor.hidden = !dividida;
      g.divisor.classList.toggle('horizontal', g.division === 'h');
      g.divisor.setAttribute('aria-orientation',
        g.division === 'h' ? 'horizontal' : 'vertical');
      g.cambiarBtn.hidden = !(dividida && esMovil());
      var ordenados = panelesOrdenados(g);
      ordenados.forEach(function (p, i) {
        /* flex fijo: sin esto el flex-grow del CSS y el ancho del
           canvas de xterm desbordan el panel sobre el vecino. */
        p.pane.style.flex = dividida
          ? (i === 0 ? '0 0 ' + (g.ratio * 100) + '%' : '1 1 0')
          : '';
        p.pane.classList.toggle('oculto-movil',
          dividida && esMovil() && g.panelActivo !== p);
      });
      /* Orden en el DOM: panel 0, divisor, panel 1, boton cambiar.
         Solo se mueve un nodo si el orden no es ya ese: mover el
         panel entre pointerdown y click hace que el navegador
         cancele el click (la X del panel no enfocado no hacia
         nada, porque activar repintaba y reordenaba aqui). */
      var deseado = [];
      ordenados.forEach(function (p, i) {
        deseado.push(p.pane);
        if (i === 0) deseado.push(g.divisor);
      });
      if (!ordenados.length) deseado.push(g.divisor);
      deseado.push(g.cambiarBtn);
      if (g.overlay) deseado.push(g.overlay);
      var actual = Array.prototype.slice.call(g.pane.children);
      var enOrden = actual.length === deseado.length &&
        deseado.every(function (n, i) { return actual[i] === n; });
      if (!enOrden) {
        deseado.forEach(function (n) { g.pane.appendChild(n); });
      }
    }

    function creaGrupo(id) {
      var g = { id: id, paneles: [], panelActivo: null, division: '', ratio: 0.5 };
      var tabEl = document.createElement('div');
      tabEl.className = 'term-tab';
      tabEl.setAttribute('role', 'tab');
      tabEl.draggable = true;
      tabEl.innerHTML = '<span class="term-dot" data-estado="reconectando"></span>' +
        '<span class="term-tab-grupo-icono" aria-hidden="true" hidden></span>' +
        '<span class="term-tab-nombre"></span>' +
        '<button class="term-tab-x" type="button" title="Cerrar pestana" ' +
        'aria-label="Cerrar pestana">' + ICON.x + '</button>';
      g.el = tabEl;
      tabsScroll.appendChild(tabEl);

      var pane = document.createElement('div');
      pane.className = 'term-grupo';
      panes.appendChild(pane);
      g.pane = pane;

      var divisor = document.createElement('div');
      divisor.className = 'term-divisor';
      divisor.hidden = true;
      divisor.tabIndex = 0;
      divisor.setAttribute('role', 'separator');
      divisor.title = 'Arrastra para redimensionar · doble clic mitad y mitad';
      divisor.setAttribute('aria-label', 'Divisor de paneles');
      pane.appendChild(divisor);
      g.divisor = divisor;
      /* Overlay oscuro durante el arrastre: tapa xterm para que no
         capture el raton y el divisor se mueva limpio. */
      var overlay = document.createElement('div');
      overlay.className = 'term-arrastre-overlay';
      overlay.hidden = true;
      pane.appendChild(overlay);
      g.overlay = overlay;
      divisor.addEventListener('dblclick', function () {
        g.ratio = 0.5;
        aplicaDivision(g);
        fitVisibles();
        guardaDivision(g);
      });
      divisor.addEventListener('keydown', function (e) {
        var paso = 0;
        if (e.key === 'ArrowLeft' || e.key === 'ArrowUp') paso = -0.02;
        if (e.key === 'ArrowRight' || e.key === 'ArrowDown') paso = 0.02;
        if (!paso) return;
        e.preventDefault();
        g.ratio = Math.min(0.85, Math.max(0.15, g.ratio + paso));
        aplicaDivision(g);
        fitVisibles();
        guardaDivision(g);
      });
      divisor.addEventListener('pointerdown', function (e) {
        if (esMovil()) return;
        e.preventDefault();
        g.arrastrando = true;
        g.pane.classList.add('arrastrando-divisor');
        g.overlay.hidden = false;
        document.body.style.cursor = g.division === 'h' ? 'row-resize' : 'col-resize';
        function mueve(ev) {
          var rect = g.pane.getBoundingClientRect();
          var r = g.division === 'h'
            ? (ev.clientY - rect.top) / rect.height
            : (ev.clientX - rect.left) / rect.width;
          g.ratio = Math.min(0.85, Math.max(0.15, r));
          aplicaDivision(g);
          g.paneles.forEach(function (p) { p.fit(); });
        }
        function suelta() {
          window.removeEventListener('pointermove', mueve);
          window.removeEventListener('pointerup', suelta);
          window.removeEventListener('pointercancel', suelta);
          g.arrastrando = false;
          g.pane.classList.remove('arrastrando-divisor');
          g.overlay.hidden = true;
          document.body.style.cursor = '';
          fitVisibles();
          guardaDivision(g);
          enfocarActiva();
        }
        window.addEventListener('pointermove', mueve);
        window.addEventListener('pointerup', suelta);
        window.addEventListener('pointercancel', suelta);
      });

      var cambiarBtn = document.createElement('button');
      cambiarBtn.className = 'btn ghost term-cambiar-panel';
      cambiarBtn.type = 'button';
      cambiarBtn.hidden = true;
      cambiarBtn.innerHTML = ICON.cambiar + '<span>Cambiar panel</span>';
      cambiarBtn.title = 'Cambiar de panel (Ctrl+Shift+O)';
      pane.appendChild(cambiarBtn);
      g.cambiarBtn = cambiarBtn;
      cambiarBtn.addEventListener('click', function () { cambiarPanel(); });

      tabEl.addEventListener('click', function (e) {
        if (e.target.closest('.term-tab-x')) return;
        activar(g);
      });
      tabEl.addEventListener('dblclick', function (e) {
        if (!e.target.closest('.term-tab-x')) renombrar(g);
      });
      tabEl.querySelector('.term-tab-x').addEventListener('click', function () {
        cerrarGrupo(g);
      });
      tabEl.addEventListener('dragstart', function (e) {
        e.dataTransfer.setData('text/plain', g.id);
        e.dataTransfer.effectAllowed = 'move';
        tabEl.classList.add('arrastrando');
      });
      tabEl.addEventListener('dragover', function (e) {
        e.preventDefault();
        var arrastrada = tabs.find(function (t) {
          return t.el.classList.contains('arrastrando');
        });
        if (!arrastrada || arrastrada === g) return;
        var rect = tabEl.getBoundingClientRect();
        var antes = e.clientX < rect.left + rect.width / 2;
        tabsScroll.insertBefore(arrastrada.el, antes ? tabEl : tabEl.nextSibling);
      });
      tabEl.addEventListener('dragend', function () {
        tabEl.classList.remove('arrastrando');
        tabs.sort(function (a, b) {
          return Array.prototype.indexOf.call(tabsScroll.children, a.el) -
            Array.prototype.indexOf.call(tabsScroll.children, b.el);
        });
        post('/sesiones/orden', { orden: tabs.map(function (t) { return t.id; }) })
          .catch(function () {});
      });

      tabs.push(g);
      return g;
    }

    function guardaDivision(g) {
      var pa = g.paneles[0];
      if (!pa) return;
      post('/sesiones/' + pa.id + '/division', { ratio: g.ratio }).catch(function () {});
    }

    function cambiarPanel() {
      if (!activa || activa.paneles.length < 2) return;
      var otro = activa.paneles.find(function (p) { return p !== activa.panelActivo; });
      if (otro) activar(activa, otro);
    }

    function dividirCon(direccion, sesionId) {
      var pa = panelActivo();
      if (!pa || !activa) return;
      var g = activa;
      var body = {
        direccion: direccion, cols: pa.term.cols, rows: pa.term.rows
      };
      if (sesionId) body.sesion_id = sesionId;
      post('/sesiones/' + pa.id + '/dividir', body).then(function (r) {
        if (!r.ok) throw new Error('HTTP ' + r.status);
        return r.json();
      }).then(function (info) {
        g.division = direccion;
        g.ratio = info.ratio || 0.5;
        var existente = buscaSesion(info.id);
        if (existente) {
          /* Sesion elegida o cambio de direccion: reagrupar sin
             recrear su terminal ni tocar su proceso. */
          existente.panel = info.panel || 0;
          existente.orden = info.orden || 0;
          existente.nombre = info.nombre || existente.nombre;
          reagrupa(existente, g.id);
          ordenaPestanas();
          activar(g, existente);
          return;
        }
        var nuevo = creaPanel(info, g);
        activar(g, nuevo);
        start(nuevo);
      }).catch(function () { sincroniza(); });
    }
    /* Al dividir una pestana simple se elige el segundo panel:
       una sesion existente (sale de pestanas, proceso intacto) o
       una terminal nueva. Ya dividida, solo cambia la direccion. */
    function dividir(direccion) {
      if (esMovil() || !activa || !panelActivo()) return;
      if (activa.paneles.length > 1) { dividirCon(direccion, null); return; }
      var elegibles = tabs.filter(function (t) {
        return t !== activa && t.paneles.length === 1;
      }).map(function (t) { return t.paneles[0]; });
      var filas = elegibles.length ? elegibles.map(function (p) {
        return '<button class="term-sesion term-elegir" type="button" data-elegir="' +
          esc(p.id) + '">' +
          '<span class="term-dot" data-estado="' +
          (p.estado === 'terminada' ? 'cerrada' :
            p.conectada ? 'conectada' : 'sin-cliente') + '"></span>' +
          '<span class="term-sesion-datos"><strong>' + esc(p.nombre) + '</strong>' +
          '<small>' + esc(estadoTexto(p)) +
          (p.proceso ? ' · ' + esc(p.proceso) : '') + '</small></span></button>';
      }).join('') : '<p class="muted">No hay otra terminal para poner en el segundo panel.</p>';
      var d = dialogo('Dividir terminal',
        '<div class="term-sesiones">' + filas + '</div>',
        '<button class="btn text" type="button" data-cerrar>Cancelar</button>' +
        '<button class="btn" type="button" data-nueva>' + ICON.plus +
        '<span>Terminal nueva</span></button>');
      d.back.querySelectorAll('[data-elegir]').forEach(function (btn) {
        btn.addEventListener('click', function () {
          var id = btn.dataset.elegir;
          d.cerrar();
          dividirCon(direccion, id);
        });
      });
      d.back.querySelector('[data-nueva]').addEventListener('click', function () {
        d.cerrar();
        dividirCon(direccion, null);
      });
      var primero = d.back.querySelector('[data-elegir]') ||
        d.back.querySelector('[data-nueva]');
      if (primero) primero.focus();
    }

    function creaPanel(info, g) {
      var tab = {
        id: info.id, nombre: info.nombre || 'Terminal',
        orden: info.orden || 0,
        estado: info.estado || 'viva', proceso: info.proceso || '',
        ocupado: !!info.ocupado, conectada: false,
        panel: info.panel || 0, grupoObj: g,
        offset: null, source: null, ended: false, backoff: 500,
        retryTimer: null, lastEvent: 0, seq: seqDe(info.id),
        inputQueue: '', pendingChunk: null, sending: false, inputTimer: null
      };
      if (info.division) g.division = info.division;
      if (info.ratio) g.ratio = info.ratio;

      var pane = document.createElement('div');
      pane.className = 'term-pane';
      g.pane.appendChild(pane);
      tab.pane = pane;
      pane.addEventListener('pointerdown', function (e) {
        /* La X del panel y «Shell nueva» no enfocan el panel:
           activar repintaba y el click se perdia (ver arriba). */
        if (e.target.closest &&
            e.target.closest('.term-panel-x,.term-reiniciar')) return;
        var gg = tab.grupoObj;
        if (activa === gg && gg.panelActivo !== tab) activar(gg, tab);
      });

      var term = new Terminal({
        cursorBlink: true, fontSize: 14, lineHeight: 1.25,
        fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, "Cascadia Mono", "JetBrains Mono", "DejaVu Sans Mono", "Liberation Mono", monospace',
        scrollback: 5000, allowProposedApi: true
      });
      tab.term = term;
      var fitAddon = null;
      if (window.FitAddon && window.FitAddon.FitAddon) {
        fitAddon = new window.FitAddon.FitAddon();
        term.loadAddon(fitAddon);
      }
      term.open(pane);
      tab.fit = function () {
        if (!visible(tab) || !fitAddon) return;
        try { fitAddon.fit(); } catch (e) {}
      };
      var reiniciarBtn = document.createElement('button');
      reiniciarBtn.className = 'btn ghost term-reiniciar';
      reiniciarBtn.type = 'button';
      reiniciarBtn.textContent = 'Shell nueva';
      reiniciarBtn.hidden = true;
      pane.appendChild(reiniciarBtn);
      tab.reiniciarBtn = reiniciarBtn;
      reiniciarBtn.addEventListener('click', function () {
        tab.fit();
        post('/sesiones/' + tab.id + '/reiniciar',
          { cols: term.cols, rows: term.rows }).then(function (r) {
          if (!r.ok) return;
          tab.estado = 'viva'; tab.ended = false; tab.conectada = false;
          pintaTab(tab.grupoObj);
          start(tab);
        }).catch(function () {});
      });
      var cerrarPanelBtn = document.createElement('button');
      cerrarPanelBtn.className = 'term-panel-x';
      cerrarPanelBtn.type = 'button';
      cerrarPanelBtn.hidden = true;
      cerrarPanelBtn.title = 'Quitar grupo (las terminales quedan como pestañas)';
      cerrarPanelBtn.setAttribute('aria-label',
        'Quitar grupo (las terminales quedan como pestañas)');
      cerrarPanelBtn.innerHTML = ICON.x;
      pane.appendChild(cerrarPanelBtn);
      tab.cerrarPanelBtn = cerrarPanelBtn;
      cerrarPanelBtn.addEventListener('pointerdown', function (e) {
        e.stopPropagation();
      });
      cerrarPanelBtn.addEventListener('click', function () { desdividirPanel(tab); });

      tab.api = {
        term: term, fit: tab.fit,
        enfocar: function () { activar(tab.grupoObj, tab); },
        enviar: function (data) { queueInput(tab, applyMods(data)); },
        limpiar: function () { term.clear(); term.focus(); }
      };

      term.onData(function (data) { queueInput(tab, applyMods(data)); });
      var resizeTimer = null;
      tab.sendResize = function () {
        if (!visible(tab)) return;
        post('/sesiones/' + tab.id + '/tamano',
          { cols: term.cols, rows: term.rows }).catch(function () {});
      };
      term.onResize(function () {
        clearTimeout(resizeTimer);
        resizeTimer = setTimeout(tab.sendResize, 120);
      });

      g.paneles.push(tab);
      if (!g.panelActivo) g.panelActivo = tab;
      pintaTab(g);
      return tab;
    }

    /* Agrupa una sesion del servidor en su pestana, creandola si
       hace falta. Sin fantasmas: lo que ya existe se reengancha. */
    function aseguraPanel(info) {
      var existente = buscaSesion(info.id);
      if (existente) return existente;
      var grupoId = info.grupo || info.id;
      var g = tabs.find(function (t) { return t.id === grupoId; });
      if (!g) g = creaGrupo(grupoId);
      return creaPanel(info, g);
    }

    function quitaSesion(id) {
      var tab = buscaSesion(id);
      if (!tab) return;
      var g = tab.grupoObj;
      if (tab.source) tab.source.close();
      clearTimeout(tab.retryTimer);
      tab.term.dispose();
      tab.pane.remove();
      g.paneles = g.paneles.filter(function (p) { return p !== tab; });
      try { localStorage.removeItem('thowishell-term-seq:' + id); } catch (e) {}
      if (!g.paneles.length) {
        var i = tabs.indexOf(g);
        g.el.remove();
        g.pane.remove();
        tabs.splice(i, 1);
        if (activa === g) {
          activa = null;
          if (tabs.length) activar(tabs[Math.min(i, tabs.length - 1)]);
          else nuevaTab();
        }
      } else {
        /* El superviviente queda a todo el espacio. */
        g.id = g.paneles[0].id;
        g.paneles[0].panel = 0;
        g.division = '';
        g.ratio = 0.5;
        if (g.panelActivo === tab) g.panelActivo = g.paneles[0];
        if (activa === g) activar(g, g.panelActivo);
      }
      pintaTodas();
    }

    /* Mueve una sesion a otra pestana (grupo) sin tocar su shell:
       desdividir en este cliente o reagrupar lo que otro cliente
       dividio/desdividio. La pestana vieja queda simple o se va. */
    function reagrupa(tab, grupoId) {
      var viejo = tab.grupoObj;
      if (viejo.id === grupoId) return viejo;
      viejo.paneles = viejo.paneles.filter(function (p) { return p !== tab; });
      var destino = tabs.find(function (t) { return t.id === grupoId; });
      var nuevo = !destino;
      if (nuevo) destino = creaGrupo(grupoId);
      tab.grupoObj = destino;
      destino.paneles.push(tab);
      destino.pane.appendChild(tab.pane);
      if (!destino.panelActivo) destino.panelActivo = tab;
      if (viejo.paneles.length === 1) {
        viejo.id = viejo.paneles[0].id;
        viejo.paneles[0].panel = 0;
        viejo.division = '';
        viejo.ratio = 0.5;
        if (viejo.panelActivo === tab) viejo.panelActivo = viejo.paneles[0];
      } else if (!viejo.paneles.length) {
        var i = tabs.indexOf(viejo);
        if (i >= 0) tabs.splice(i, 1);
        viejo.el.remove();
        viejo.pane.remove();
        if (activa === viejo) activa = destino;
      }
      if (nuevo && tabs.indexOf(viejo) >= 0) {
        /* La pestana devuelta va justo despues de la dividida. */
        tabs.splice(tabs.indexOf(destino), 1);
        tabs.splice(tabs.indexOf(viejo) + 1, 0, destino);
        tabsScroll.insertBefore(destino.el, viejo.el.nextSibling);
      }
      return destino;
    }

    /* Orden visual segun el orden del servidor (panel 0 manda). */
    function ordenaPestanas() {
      tabs.sort(function (a, b) {
        var pa = a.paneles.find(function (p) { return p.panel === 0; }) || a.paneles[0];
        var pb = b.paneles.find(function (p) { return p.panel === 0; }) || b.paneles[0];
        return ((pa && pa.orden) || 0) - ((pb && pb.orden) || 0);
      });
      tabs.forEach(function (g) { tabsScroll.appendChild(g.el); });
    }

    /* Quitar grupo: la X de un panel deshace la division y ambas
       vuelven como pestanas arriba, sesiones y procesos intactos.
       Cerrar permanente: X de la pestana (en grupo, ambas) o matar
       desde Sesiones. */
    function desdividirPanel(tab) {
      var g = tab.grupoObj;
      if (g.paneles.length < 2) return;
      var eraPanel0 = tab.panel === 0;
      post('/sesiones/' + tab.id + '/desdividir', {})
        .then(function (r) { return r.ok ? r.json() : null; })
        .then(function (info) {
          if (!info) return;
          tab.nombre = info.nombre || tab.nombre;
          tab.orden = info.orden || 0;
          tab.panel = 0;
          var destino = reagrupa(tab, tab.id);
          if (eraPanel0 && tabs.indexOf(g) >= 0) {
            /* Orden visual de los paneles: el panel 0 va primero. */
            tabs.splice(tabs.indexOf(destino), 1);
            tabs.splice(tabs.indexOf(g), 0, destino);
            tabsScroll.insertBefore(destino.el, g.el);
          }
          destino.division = '';
          destino.ratio = 0.5;
          activar(destino, tab);
        }).catch(function () {});
    }

    function describeSesion(p) {
      if (p.estado === 'terminada') return '«' + p.nombre + '» (terminada)';
      if (p.ocupado) {
        return '«' + p.nombre + '» con «' + (p.proceso || 'un proceso') +
          '» en curso';
      }
      return '«' + p.nombre + '» (shell sin proceso en curso)';
    }
    /* Cerrar: la simple con proceso confirma nombrando el proceso;
       el grupo SIEMPRE confirma nombrando AMBAS sesiones y sus
       procesos en curso (con datos frescos del servidor), para no
       matar una sola por accidente. Separarlas sin cerrar es
       Quitar grupo, la X de un panel. */
    function cerrarGrupo(g) {
      function hazlo() {
        g.paneles.slice().forEach(function (p) {
          post('/sesiones/' + p.id + '/cerrar', {}).catch(function () {});
          quitaSesion(p.id);
        });
      }
      if (esGrupo(g)) {
        get('/sesiones').then(function (r) { return r.json(); })
          .then(function (data) {
            (data.sesiones || []).forEach(function (info) {
              var p = buscaSesion(info.id);
              if (!p) return;
              p.nombre = info.nombre;
              p.proceso = info.proceso;
              p.ocupado = info.ocupado;
              if (!p.ended) p.estado = info.estado;
            });
          }).catch(function () {}).then(function () {
            if (!esGrupo(g)) return; // otro cliente lo deshizo
            confirmar('Cerrar grupo',
              'Se cerrara el grupo «' + nombreGrupo(g) + '» y se mataran ' +
              'AMBAS sesiones: ' +
              panelesOrdenados(g).map(describeSesion).join(' y ') +
              '. No se puede recuperar. Para separarlas sin cerrar nada, ' +
              'cancela y usa Quitar grupo (boton en la barra o X de un panel).',
              'Cerrar ambas').then(function (ok) { if (ok) hazlo(); });
          });
        return;
      }
      var p = g.paneles[0];
      if (p && p.ocupado && p.estado === 'viva') {
        confirmar('Cerrar pestana',
          'La pestana ' + describeSesion(p) + '. Se matara su sesion.',
          'Cerrar y matar').then(function (ok) { if (ok) hazlo(); });
      } else {
        hazlo();
      }
    }

    function nuevaTab() {
      var pa = panelActivo();
      var cols = pa ? pa.term.cols : 100;
      var rows = pa ? pa.term.rows : 30;
      post('/sesiones', { cols: cols, rows: rows }).then(function (r) {
        if (!r.ok) throw new Error('HTTP ' + r.status);
        return r.json();
      }).then(function (d) {
        d.estado = d.estado || 'viva';
        var tab = aseguraPanel(d);
        activar(tab.grupoObj, tab);
        start(tab);
      }).catch(function () {});
    }

    /* ---------- Entrada encolada por pestana ---------- */
    var mods = { ctrl: false, alt: false };
    var modButtons = {};
    function setMod(name, on) {
      mods[name] = on;
      if (modButtons[name]) modButtons[name].classList.toggle('active', on);
      if (modButtons[name]) modButtons[name].classList.toggle('on', on);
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
    function queueInput(tab, data) {
      if (tab.inputQueue.length > 512 * 1024) return;
      tab.inputQueue += data;
      if (!tab.inputTimer) tab.inputTimer = setTimeout(function () {
        tab.inputTimer = null; flushInput(tab);
      }, 8);
    }
    function flushInput(tab) {
      if (tab.sending) return;
      if (!tab.pendingChunk) {
        if (!tab.inputQueue) return;
        tab.pendingChunk = { seq: ++tab.seq, data: tab.inputQueue.slice(0, 16384) };
        tab.inputQueue = tab.inputQueue.slice(tab.pendingChunk.data.length);
        guardaSeq(tab);
      }
      tab.sending = true;
      var chunk = tab.pendingChunk;
      post('/sesiones/' + tab.id + '/entrada',
        { cliente: cliente, seq: chunk.seq, data: b64encode(chunk.data) })
        .then(function (r) {
          tab.sending = false;
          if (r.ok) { tab.pendingChunk = null; flushInput(tab); }
          else if (r.status === 404) quitaSesion(tab.id);
          else if (r.status === 410) finish(tab);
          else scheduleRetry(tab);
        })
        .catch(function () { tab.sending = false; scheduleRetry(tab); });
    }

    /* ---------- Conexion SSE por pestana ---------- */
    function scheduleRetry(tab, now) {
      if (tab.ended || tab.retryTimer) return;
      tab.conectada = false;
      pintaTab(tab.grupoObj);
      var wait = now ? 50 : tab.backoff + Math.random() * tab.backoff * 0.5;
      tab.backoff = Math.min(tab.backoff * 2, 15000);
      tab.retryTimer = setTimeout(function () {
        tab.retryTimer = null; start(tab);
      }, wait);
    }
    function connect(tab) {
      if (tab.source) tab.source.close();
      var url = base + '/sesiones/' + tab.id + '/flujo';
      if (tab.offset !== null) url += '?desde=' + tab.offset;
      var source = new EventSource(url);
      tab.source = source;
      tab.lastEvent = Date.now();
      source.addEventListener('hola', function (ev) {
        tab.lastEvent = Date.now();
        var h = {};
        try { h = JSON.parse(ev.data); } catch (e) {}
        if (h.estado) tab.estado = h.estado;
        if (h.truncado && tab.offset !== null && h.desde > tab.offset) {
          tab.term.writeln('\r\n\x1b[38;5;244m— salida omitida —\x1b[0m');
        }
        /* El replay viene DESPUES del hola: el offset queda en el
           inicio del replay (h.desde), no en h.total, o el manejador
           de data lo descartaria como duplicado. */
        if (tab.offset === null || h.total < tab.offset || h.desde > tab.offset) {
          tab.offset = h.desde;
        }
        pintaTab(tab.grupoObj);
      });
      source.addEventListener('data', function (ev) {
        tab.lastEvent = Date.now();
        var end = parseInt(ev.lastEventId, 10);
        if (!isNaN(end) && tab.offset !== null && end <= tab.offset) return;
        tab.term.write(b64decode(ev.data));
        if (!isNaN(end)) tab.offset = end;
      });
      source.addEventListener('ping', function () { tab.lastEvent = Date.now(); });
      source.addEventListener('end', function () { finish(tab); });
      source.onopen = function () {
        tab.lastEvent = Date.now();
        tab.backoff = 500;
        tab.conectada = true;
        pintaTab(tab.grupoObj);
        if (visible(tab)) tab.fit();
        tab.sendResize();
        flushInput(tab);
      };
      source.onerror = function () {
        if (tab.ended) return;
        source.close();
        if (tab.source === source) tab.source = null;
        scheduleRetry(tab);
      };
    }
    function finish(tab) {
      if (tab.ended) return;
      tab.ended = true;
      tab.estado = 'terminada';
      tab.conectada = false;
      tab.ocupado = false;
      if (tab.source) { tab.source.close(); tab.source = null; }
      tab.term.writeln('\r\n\x1b[38;5;244m— sesión terminada —\x1b[0m');
      pintaTab(tab.grupoObj);
    }
    function start(tab) {
      if (tab.ended) return;
      tab.fit();
      post('/sesiones', {
        id: tab.id, cols: tab.term.cols, rows: tab.term.rows
      }).then(function (r) {
        if (!r.ok) throw new Error('HTTP ' + r.status);
        return r.json();
      }).then(function (d) {
        if (d.id !== tab.id) {
          /* El servidor no conocia la sesion y creo otra: se adopta
             el id nuevo en la misma pestana, sin duplicar. */
          tab.id = d.id;
          tab.offset = null;
          tab.pendingChunk = null; tab.inputQueue = '';
          tab.term.clear();
        }
        if (d.estado) tab.estado = d.estado;
        if (d.nombre) tab.nombre = d.nombre;
        pintaTab(tab.grupoObj);
        connect(tab);
      }).catch(function () { scheduleRetry(tab); });
    }

    /* Vigilante: sin datos ni ping en 25 s, la conexion esta muerta
       aunque el navegador no lo haya notado (redes muy malas). */
    function todasSesiones() {
      var out = [];
      tabs.forEach(function (g) { out = out.concat(g.paneles); });
      return out;
    }
    setInterval(function () {
      todasSesiones().forEach(function (tab) {
        if (!tab.ended && tab.source && Date.now() - tab.lastEvent > 25000) {
          tab.source.close(); tab.source = null;
          scheduleRetry(tab, true);
        }
      });
    }, 5000);
    window.addEventListener('online', function () {
      todasSesiones().forEach(function (tab) {
        if (!tab.ended && !tab.source) scheduleRetry(tab, true);
      });
    });
    if (window.ResizeObserver) {
      new ResizeObserver(function () { fitVisibles(); }).observe(panes);
    }
    window.addEventListener('resize', function () { pintaTodas(); fitVisibles(); });

    /* Sincroniza con el servidor: nombres, proceso/ocupado y
       pestanas creadas o cerradas desde otro cliente. */
    function sincroniza() {
      get('/sesiones').then(function (r) { return r.json(); }).then(function (data) {
        var lista = data.sesiones || [];
        var vistos = {};
        lista.forEach(function (info) {
          vistos[info.id] = true;
          var tab = buscaSesion(info.id);
          if (!tab) {
            tab = aseguraPanel(info);
            start(tab);
          } else {
            tab.nombre = info.nombre;
            tab.proceso = info.proceso;
            tab.ocupado = info.ocupado;
            tab.orden = info.orden || 0;
            if (info.grupo && info.grupo !== tab.grupoObj.id) {
              reagrupa(tab, info.grupo);
            }
            tab.panel = info.panel || 0;
            if (!tab.ended) tab.estado = info.estado;
            tab.grupoObj.division = info.division || '';
            if (info.ratio && !tab.grupoObj.arrastrando) {
              tab.grupoObj.ratio = info.ratio;
            }
          }
        });
        todasSesiones().forEach(function (tab) {
          if (!vistos[tab.id]) quitaSesion(tab.id);
        });
        ordenaPestanas();
        pintaTodas();
      }).catch(function () {});
    }
    setInterval(sincroniza, 10000);

    /* ---------- Copiar salida del panel activo ---------- */
    function textoSalida(tab) {
      var buf = tab.term.buffer.active, lineas = [];
      for (var i = 0; i < buf.length; i++) {
        var linea = buf.getLine(i);
        lineas.push(linea ? linea.translateToString(true) : '');
      }
      while (lineas.length && !lineas[lineas.length - 1].trim()) lineas.pop();
      return lineas.join('\n');
    }
    function copiarFallback(texto) {
      var ta = document.createElement('textarea');
      ta.value = texto; ta.setAttribute('readonly', '');
      ta.style.position = 'fixed'; ta.style.opacity = '0';
      document.body.appendChild(ta);
      ta.select(); ta.setSelectionRange(0, texto.length);
      var ok = false;
      try { ok = document.execCommand('copy'); } catch (e) {}
      document.body.removeChild(ta);
      return ok;
    }
    function copiarSalida(btn) {
      var tab = panelActivo();
      if (!tab) return;
      var texto = textoSalida(tab);
      function feedback(ok) {
        var antes = btn.innerHTML;
        btn.innerHTML = ok ? ICON.palomita : ICON.x;
        btn.title = ok ? 'Copiado' : 'No se pudo copiar';
        btn.disabled = true;
        setTimeout(function () {
          btn.innerHTML = antes; btn.title = 'Copiar salida';
          btn.disabled = false;
        }, 1600);
        if (!ok) window.prompt('Copia la salida:', texto);
      }
      if (navigator.clipboard && window.isSecureContext) {
        navigator.clipboard.writeText(texto).then(
          function () { feedback(true); },
          function () { feedback(copiarFallback(texto)); });
      } else {
        /* http://IP de LAN: no hay navigator.clipboard. */
        feedback(copiarFallback(texto));
      }
    }

    /* ---------- Atajos y botones ---------- */
    el.querySelector('[data-accion="nueva"]').addEventListener('click', nuevaTab);
    el.querySelector('[data-accion="sesiones"]').addEventListener('click', sesiones);
    el.querySelector('[data-accion="copiar"]').addEventListener('click', function () {
      copiarSalida(this);
    });
    el.querySelector('[data-accion="dividir-v"]').addEventListener('click', function () { dividir('v'); });
    el.querySelector('[data-accion="dividir-h"]').addEventListener('click', function () { dividir('h'); });
    quitarGrupoBtn.addEventListener('click', function () {
      if (activa && esGrupo(activa)) {
        desdividirPanel(activa.panelActivo || activa.paneles[0]);
      }
    });
    document.addEventListener('keydown', function (e) {
      if (document.querySelector('.backdrop.open')) return;
      var k = e.key;
      if (e.ctrlKey && e.shiftKey && (k === 'T' || k === 't')) {
        e.preventDefault(); e.stopPropagation(); nuevaTab();
      } else if (e.ctrlKey && k === 'Tab') {
        e.preventDefault(); e.stopPropagation();
        if (tabs.length < 2) return;
        var i = tabs.indexOf(activa);
        var n = e.shiftKey ? (i - 1 + tabs.length) % tabs.length
          : (i + 1) % tabs.length;
        activar(tabs[n]);
      } else if (e.ctrlKey && e.shiftKey && (k === 'W' || k === 'w')) {
        e.preventDefault(); e.stopPropagation();
        if (activa) cerrarGrupo(activa);
      } else if (e.altKey && /^[1-9]$/.test(k)) {
        var idx = parseInt(k, 10) - 1;
        if (tabs[idx]) {
          e.preventDefault(); e.stopPropagation(); activar(tabs[idx]);
        }
      } else if (e.altKey && e.shiftKey && (k === 'V' || k === 'v')) {
        if (!esMovil()) { e.preventDefault(); e.stopPropagation(); dividir('v'); }
      } else if (e.altKey && e.shiftKey && (k === 'H' || k === 'h')) {
        if (!esMovil()) { e.preventDefault(); e.stopPropagation(); dividir('h'); }
      } else if (e.ctrlKey && e.shiftKey && (k === 'O' || k === 'o')) {
        e.preventDefault(); e.stopPropagation(); cambiarPanel();
      } else if (k === 'F2' && activa) {
        e.preventDefault(); e.stopPropagation(); renombrar(activa);
      }
    }, true);

    /* Teclas extra estilo Termux para movil: una sola barra que
       escribe en la pestana activa. */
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
            if (!panelActivo()) return;
            if (k[2]) { setMod(k[2], !mods[k[2]]); return; }
            queueInput(panelActivo(), applyMods(k[1]));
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

    /* Arranque: las pestanas del servidor, tal cual. Solo si no hay
       ninguna se crea la primera. Recargar reengancha las mismas. */
    get('/sesiones').then(function (r) { return r.json(); }).then(function (data) {
      var lista = data.sesiones || [];
      if (!lista.length) { nuevaTab(); return; }
      lista.forEach(function (info) { aseguraPanel(info); });
      var guardada = null;
      try { guardada = localStorage.getItem('thowishell-term-activa'); } catch (e) {}
      /* Consola de atajo: /terminal?sesion=<id> abre esa pestana. */
      var pedida = null;
      try { pedida = new URLSearchParams(location.search).get('sesion'); } catch (e) {}
      var inicial = tabs.find(function (t) { return t.id === pedida; }) ||
        tabs.find(function (t) { return t.id === guardada; }) || tabs[0];
      activar(inicial);
      todasSesiones().forEach(start);
    }).catch(function () { nuevaTab(); });

    return {
      nueva: nuevaTab,
      sesiones: sesiones,
      get term() { var pa = panelActivo(); return pa ? pa.term : null; },
      fit: function () { fitVisibles(); }
    };
  }

  window.ThowiTerminal = { mount: mount };

  var el = document.getElementById('term');
  if (el && el.dataset.csrf !== undefined) {
    window.__thowiTermTabs = mount(el, { base: '/terminal', csrf: el.dataset.csrf });
    if (window.__thowiPaintTheme) window.__thowiPaintTheme();
  }
})();
