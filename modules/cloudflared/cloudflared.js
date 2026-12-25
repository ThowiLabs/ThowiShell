/* Modulo Cloudflared: detecta el login sin recargar a mano.
   Mientras la cuenta no este conectada (login en curso o esperando
   un cert.pem valido), consulta el estado cada pocos segundos y
   recarga una sola vez al conectar, al aparecer la URL de
   autorizacion o al terminar el login con error. */
(function () {
  var caja = document.getElementById('cloudflared-login');
  if (!caja) return;
  var teniaURL = caja.getAttribute('data-tiene-url') === '1';
  var intentos = 0;
  function consultar() {
    intentos++;
    if (intentos > 300) return; // ~15 min: deja de consultar
    fetch('/modules/cloudflared/login/status', { credentials: 'same-origin' })
      .then(function (r) { return r.ok ? r.json() : null; })
      .then(function (d) {
        if (!d) { setTimeout(consultar, 3000); return; }
        if (d.conectado) {
          location.replace('/modules/cloudflared?ok=' +
            encodeURIComponent('Cuenta de Cloudflare conectada.'));
          return;
        }
        if (d.login_en_curso && d.url_autorizacion && !teniaURL) {
          location.reload();
          return;
        }
        if (!d.login_en_curso && d.error) {
          location.replace('/modules/cloudflared?err=' + encodeURIComponent(d.error));
          return;
        }
        setTimeout(consultar, 2500);
      })
      .catch(function () { setTimeout(consultar, 3000); });
  }
  setTimeout(consultar, 2000);
})();
