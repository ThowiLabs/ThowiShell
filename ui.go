package main

import (
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Diseño Material 3 (Material Studio): tokens claro/oscuro, sidebar,
// tarjetas y botones del kit, aplicado a todo el sitio.
const pageCSS = `
:root{color-scheme:light;
--primary:#6750a4;--on-primary:#fff;--primary-container:#eaddff;--on-primary-container:#21005d;
--secondary:#625b71;--secondary-container:#e8def8;--on-secondary-container:#1d192b;
--tertiary:#7d5260;--tertiary-container:#ffd8e4;--on-tertiary-container:#31101d;
--surface:#fdf7ff;--surface-container-lowest:#fff;--surface-container-low:#f7f1fa;--surface-container:#f1ecf4;--surface-container-high:#ece6f0;--surface-container-highest:#e6e0e9;
--on-surface:#1d1b20;--on-surface-variant:#49454f;--outline:#79747e;--outline-variant:#cac4d0;
--success:#386a20;--success-bg:#d7f5c1;--danger:#ba1a1a;--danger-bg:#ffdad6;
--shadow:0 1px 2px #211a2b14,0 6px 18px #211a2b0d;--radius:18px;--radius-sm:12px;--side:252px;
font:14px/1.5 Inter,Roboto,"Segoe UI",system-ui,-apple-system,sans-serif}
[data-theme="dark"]{color-scheme:dark;
--primary:#d0bcff;--on-primary:#381e72;--primary-container:#4f378b;--on-primary-container:#eaddff;
--secondary:#ccc2dc;--secondary-container:#4a4458;--on-secondary-container:#e8def8;
--tertiary:#efb8c8;--tertiary-container:#633b48;--on-tertiary-container:#ffd8e4;
--surface:#141218;--surface-container-lowest:#0f0d13;--surface-container-low:#1d1a22;--surface-container:#211f26;--surface-container-high:#2b2930;--surface-container-highest:#36343b;
--on-surface:#e6e0e9;--on-surface-variant:#cac4d0;--outline:#938f99;--outline-variant:#49454f;
--success:#a5d68c;--success-bg:#203719;--danger:#ffb4ab;--danger-bg:#601410;
--shadow:0 1px 2px #0005,0 8px 24px #0003}
*{box-sizing:border-box}
body{margin:0;background:var(--surface);color:var(--on-surface);transition:background .2s,color .2s}
button,input,select,textarea{font:inherit}
a{color:var(--primary);text-decoration:none}
svg{width:20px;height:20px;fill:none;stroke:currentColor;stroke-width:1.8;stroke-linecap:round;stroke-linejoin:round;flex:none}
.sidebar{position:fixed;inset:0 auto 0 0;width:var(--side);padding:22px 14px;background:var(--surface-container-low);border-right:1px solid var(--outline-variant);display:flex;flex-direction:column;z-index:20;transition:transform .25s}
.brand{display:flex;align-items:center;gap:12px;padding:2px 12px 25px}
.brand-mark{width:38px;height:38px;object-fit:contain;flex:none}
.brand strong{font-size:16px;letter-spacing:-.3px}
.brand small{display:block;color:var(--on-surface-variant);font-size:11px;margin-top:1px}
.sidebar .brand{flex-direction:column;text-align:center;gap:6px;padding:6px 8px 22px;margin-bottom:6px;border-bottom:1px solid var(--outline-variant)}
.sidebar .brand-mark{width:min(120px,100%);height:auto;aspect-ratio:1;filter:drop-shadow(0 10px 18px #6750a433)}
.sidebar .brand strong,.sidebar .brand small{max-width:100%;overflow-wrap:break-word}
.sidebar-resize{position:absolute;top:0;right:-4px;width:8px;height:100%;cursor:col-resize;touch-action:none;z-index:21;outline:none}
.sidebar-resize::after{content:"";position:absolute;top:0;right:3px;width:2px;height:100%;background:transparent;transition:background .15s}
.sidebar-resize:hover::after,.sidebar-resize:focus-visible::after,body.sidebar-resizing .sidebar-resize::after{background:var(--primary)}
body.sidebar-resizing{cursor:col-resize;user-select:none}
body.sidebar-resizing .sidebar,body.sidebar-resizing .main{transition:none}
.sidebar .brand strong{font-size:21px;letter-spacing:-.5px}
.sidebar .brand small{font-size:12px;margin-top:2px}
.nav-label{padding:14px 12px 7px;color:var(--on-surface-variant);font-size:10px;font-weight:800;letter-spacing:1.2px;text-transform:uppercase}
.nav{display:grid;gap:4px}
.nav a,.nav button{display:flex;align-items:center;gap:12px;min-height:42px;padding:0 14px;border-radius:100px;color:var(--on-surface-variant);font-weight:600;background:transparent;border:0;cursor:pointer;width:100%;text-align:left;transition:.18s;white-space:nowrap;font-size:14px}
.nav a:hover,.nav button:hover{background:var(--surface-container-high)}
.nav a.active{background:var(--secondary-container);color:var(--on-secondary-container)}
.side-bottom{margin-top:auto}.side-version{padding:10px 12px 0;color:var(--on-surface-variant);font-size:11px;text-align:center}
.main{margin-left:var(--side);min-width:0;transition:margin-left .24s ease}
body.sidebar-hidden .sidebar{transform:translateX(-105%)}
body.sidebar-hidden .main{margin-left:0}
.sidebar-scrim{display:none}
.topbar{height:72px;position:sticky;top:0;z-index:10;background:color-mix(in srgb,var(--surface) 88%,transparent);backdrop-filter:blur(16px);border-bottom:1px solid var(--outline-variant);display:flex;align-items:center;justify-content:space-between;padding:0 clamp(18px,4vw,48px);gap:18px}
.top-left,.top-actions{display:flex;align-items:center;gap:12px}
.eyebrow{font-size:11px;color:var(--on-surface-variant);font-weight:700;letter-spacing:.7px;text-transform:uppercase}
.top-title{font-size:15px;font-weight:700}
.icon-btn{width:40px;height:40px;display:grid;place-items:center;border:0;border-radius:50%;background:transparent;color:var(--on-surface-variant);cursor:pointer;transition:.2s}
.icon-btn:hover{background:var(--surface-container-high)}
main{max-width:1100px;margin:auto;padding:32px clamp(18px,4vw,48px) 70px;width:100%}
h1{font-size:clamp(24px,3.5vw,32px);line-height:1.15;letter-spacing:-.8px;margin:0 0 22px;font-weight:750}
h2{display:flex;align-items:center;gap:8px;font-size:16px;margin:0 0 14px;letter-spacing:-.3px}
.card{background:var(--surface-container-low);border:1px solid var(--outline-variant);border-radius:var(--radius);padding:20px;margin-bottom:16px;box-shadow:var(--shadow)}
label{display:block;font-size:12px;color:var(--on-surface-variant);font-weight:650;margin:0 0 6px}
input,select,textarea{width:100%;height:48px;background:var(--surface-container-high);border:1px solid transparent;border-bottom:1px solid var(--outline);border-radius:8px 8px 4px 4px;padding:0 14px;color:var(--on-surface);outline:none;transition:.18s;margin-bottom:14px}
textarea{height:auto;min-height:94px;padding-top:12px;resize:vertical}
input:hover,select:hover{background:var(--surface-container-highest)}
input:focus,select:focus,textarea:focus{border:2px solid var(--primary);padding-left:13px}
input[type=file]{height:auto;padding:12px 14px}
input[type=checkbox],input[type=radio]{width:17px;height:17px;accent-color:var(--primary)}
.btn{display:inline-flex;align-items:center;justify-content:center;gap:9px;min-height:40px;padding:0 18px;border:1px solid transparent;border-radius:100px;font-weight:700;font-size:13px;background:var(--primary);color:var(--on-primary);box-shadow:var(--shadow);cursor:pointer;white-space:nowrap;transition:.18s}
.btn:hover{filter:brightness(1.06)}
.btn:active{transform:scale(.97)}
.btn svg{width:18px;height:18px}
.btn.ghost{background:var(--secondary-container);color:var(--on-secondary-container);box-shadow:none}
.btn.danger{background:var(--danger-bg);color:var(--danger);box-shadow:none}
.btn:focus-visible,.icon-btn:focus-visible{outline:3px solid color-mix(in srgb,var(--primary) 42%,transparent);outline-offset:2px}
.err{background:var(--danger-bg);color:var(--danger);border-radius:13px;padding:13px 15px;margin-bottom:14px;font-size:13px}
.ok{background:var(--success-bg);color:var(--success);border-radius:13px;padding:13px 15px;margin-bottom:14px;word-break:break-all;font-size:13px}
code,pre{font-family:ui-monospace,Menlo,Consolas,monospace}
pre{background:var(--surface-container);border:1px solid var(--outline-variant);border-radius:var(--radius-sm);padding:14px;overflow:auto;font-size:13px}
table{width:100%;border-collapse:collapse;font-size:13px}
th{text-align:left;color:var(--on-surface-variant);font-size:10px;letter-spacing:.65px;text-transform:uppercase;font-weight:800;padding:11px 10px;border-bottom:1px solid var(--outline-variant)}
td{padding:13px 10px;border-bottom:1px solid var(--outline-variant);vertical-align:middle}
tbody tr:hover{background:var(--surface-container)}
.muted{color:var(--on-surface-variant);font-size:13px}
.badge{display:inline-block;padding:3px 10px;border-radius:100px;background:var(--surface-container-high);color:var(--on-surface-variant);font-size:11px;font-weight:700;white-space:nowrap}
.badge.ok{background:var(--success-bg);color:var(--success)}
.metrics-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(280px,1fr));gap:16px}
.metric{margin-bottom:0}
.metric-head{display:flex;align-items:baseline;justify-content:space-between;gap:12px;margin-bottom:8px}
.metric-head span{color:var(--on-surface-variant);font-size:12px;font-weight:800;letter-spacing:.8px;text-transform:uppercase}
.metric-head strong{font-size:26px;letter-spacing:-.6px}
.metric canvas{width:100%;height:110px;display:block}
body.term-page{height:100dvh;overflow:hidden}
body.term-page .main{height:100dvh;display:flex;flex-direction:column;min-height:0}
body.term-page main{flex:1;min-height:0;max-width:none;margin:0;padding:0;display:flex}
#term{flex:1;min-width:0;min-height:0;position:relative;background:var(--surface);padding:10px 12px;overflow:hidden}
#term .xterm{height:100%}
.term-status{position:absolute;top:10px;right:12px;width:9px;height:9px;border-radius:50%;background:var(--success);z-index:5;pointer-events:none;transition:background .2s}
.term-status[data-estado="reconectando"]{background:#e8a13d;animation:term-pulse 1s ease-in-out infinite}
.term-status[data-estado="cerrada"]{background:var(--danger);animation:none}
@keyframes term-pulse{50%{opacity:.35}}
#term .xterm,#term .xterm-viewport,#term .xterm-screen{scrollbar-width:none;-ms-overflow-style:none}
#term .xterm-viewport::-webkit-scrollbar,#term::-webkit-scrollbar{display:none;width:0;height:0}
.tk-keys{background:var(--surface-container)!important;border-color:var(--outline-variant)!important}
.tk-key{background:var(--surface-container-high)!important;color:var(--on-surface)!important;border-color:var(--outline-variant)!important}
.tk-key.on{background:var(--primary)!important;color:var(--on-primary)!important}
body.login-page{background:radial-gradient(900px 520px at 50% -10%,var(--primary-container),transparent 65%),var(--surface);min-height:100dvh;display:grid;place-items:center;padding:22px 16px}
.login{width:min(860px,100%);position:relative}
.login-card{display:grid;grid-template-columns:1fr 1.1fr;background:var(--surface-container-low);border:1px solid var(--outline-variant);border-radius:28px;box-shadow:var(--shadow);overflow:hidden}
.login-brand{display:flex;flex-direction:column;align-items:center;justify-content:center;text-align:center;gap:8px;padding:44px 28px;background:linear-gradient(160deg,var(--primary-container),var(--surface-container-low) 88%)}
.login-brand img{width:168px;height:168px;object-fit:contain;filter:drop-shadow(0 14px 24px #6750a440)}
.login-brand strong{font-size:30px;letter-spacing:-.8px;line-height:1.1}
.login-brand small{color:var(--on-surface-variant);font-size:13px}
.login-form{padding:44px 40px;display:flex;flex-direction:column;justify-content:center}
.login-form h1{font-size:24px;margin:0 0 24px}
.login-form h2{font-size:24px;margin:0 0 14px;display:flex;align-items:center;gap:10px;letter-spacing:-.4px}
.login-form h2 svg{width:24px;height:24px;flex:none}
.login-form p{margin:0 0 20px}
.login .theme-corner{position:absolute;top:14px;right:14px;z-index:2}
@media(max-width:680px){.login-card{grid-template-columns:1fr}.login-brand{padding:34px 24px 8px;background:transparent}.login-brand img{width:132px;height:132px}.login-brand strong{font-size:26px}.login-form{padding:20px 26px 34px}.login-form h1,.login-form h2{text-align:center;justify-content:center}}
.page-head{display:flex;align-items:center;justify-content:space-between;gap:16px;flex-wrap:wrap;margin-bottom:22px}
.page-head h1{margin:0}
.btn.text{background:transparent;color:var(--primary);box-shadow:none}
.backdrop{position:fixed;inset:0;background:#17131f80;z-index:50;display:none;place-items:center;padding:18px}
.backdrop.open{display:grid}
.dialog{width:min(1004px,100%);max-height:calc(100vh - 36px);overflow:auto;background:var(--surface-container);border-radius:28px;padding:25px;box-shadow:0 20px 60px #0003;animation:pop .18s ease-out}
.dialog-head{display:flex;align-items:center;justify-content:space-between;gap:12px;margin-bottom:16px}
.dialog h3{margin:0;font-size:21px;letter-spacing:-.3px}
.dialog-actions{display:flex;justify-content:flex-end;gap:8px;margin-top:6px}
.dialog.confirm{width:min(480px,100%)}
.confirm-text{color:var(--on-surface-variant);font-size:14px;margin:0 0 18px;word-break:break-word}
@keyframes pop{from{opacity:0;transform:translateY(8px) scale(.98)}to{opacity:1;transform:none}}
@media(max-width:760px){:root{--side:270px}.sidebar{width:270px;transform:translateX(-102%);box-shadow:var(--shadow)}.sidebar-resize{display:none}body.sidebar-open .sidebar{transform:translateX(0)}body.sidebar-hidden .sidebar{transform:translateX(-102%)}.main,body.sidebar-hidden .main{margin-left:0}.topbar{height:64px}main{padding-top:24px}.sidebar-scrim.show{display:block;position:fixed;inset:0;background:#17131f66;backdrop-filter:blur(2px);z-index:19}table{display:block;overflow-x:auto}}
@media(prefers-reduced-motion:reduce){*{transition-duration:.12s!important}}
`

const (
	iconTerm   = `<svg viewBox="0 0 24 24"><path d="m4 17 6-5-6-5"/><path d="M12 19h8"/></svg>`
	iconKey    = `<svg viewBox="0 0 24 24"><circle cx="8" cy="15" r="4"/><path d="m11 12 9-9"/><path d="M15 5l3 3"/></svg>`
	iconPlug   = `<svg viewBox="0 0 24 24"><path d="M9 2v6M15 2v6M6 8h12v3a6 6 0 0 1-12 0z"/><path d="M12 17v5"/></svg>`
	iconLogout = `<svg viewBox="0 0 24 24"><path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/><path d="m16 17 5-5-5-5"/><path d="M21 12H9"/></svg>`
	iconPlus   = `<svg viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg>`
	iconMenu   = `<svg viewBox="0 0 24 24"><path d="M4 6h16M4 12h16M4 18h16"/></svg>`
	iconMoon   = `<svg viewBox="0 0 24 24"><path d="M20.5 15.5A8.5 8.5 0 0 1 8.5 3.5 8.5 8.5 0 1 0 20.5 15.5Z"/></svg>`
	iconSun    = `<svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="4"/><path d="M12 2v2m0 16v2M4.9 4.9l1.4 1.4m11.4 11.4 1.4 1.4M2 12h2m16 0h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/></svg>`
	iconTrash  = `<svg viewBox="0 0 24 24"><path d="M3 6h18M8 6V4h8v2M6 6l1 15h10l1-15"/></svg>`
	iconCheck  = `<svg viewBox="0 0 24 24"><path d="m4 12.5 5 5L20 6.5"/></svg>`
	iconX      = `<svg viewBox="0 0 24 24"><path d="M6 6l12 12M18 6L6 18"/></svg>`
)

// themeInit corre antes de pintar: preferencia guardada o del sistema.
const themeInit = `<script>(function(){try{var t=localStorage.getItem('thowishell-theme');if(t!=='dark'&&t!=='light'){t=matchMedia('(prefers-color-scheme: dark)').matches?'dark':'light'}document.documentElement.dataset.theme=t;if(innerWidth>760){var w=parseInt(localStorage.getItem('thowishell-side'),10);if(w>=200&&w<=420)document.documentElement.style.setProperty('--side',w+'px')}}catch(e){document.documentElement.dataset.theme='dark'}})();</script>`

const themeJS = `<script>(function(){
function termTheme(){if(!window.__thowiTerm)return;var d=document.documentElement.dataset.theme==='dark';
window.__thowiTerm.term.options.theme=d?{background:'#141218',foreground:'#e6e0e9',cursor:'#d0bcff',cursorAccent:'#141218',selectionBackground:'rgba(208,188,255,.35)',black:'#211f26',red:'#ffb4ab',green:'#a5d68c',yellow:'#f2ca63',blue:'#d0bcff',magenta:'#efb8c8',cyan:'#a8c7fa',white:'#e6e0e9',brightBlack:'#938f99',brightWhite:'#ffffff'}:{background:'#fdf7ff',foreground:'#1d1b20',cursor:'#6750a4',cursorAccent:'#fdf7ff',selectionBackground:'rgba(103,80,164,.30)',black:'#1d1b20',red:'#ba1a1a',green:'#386a20',yellow:'#785900',blue:'#6750a4',magenta:'#7d5260',cyan:'#00639b',white:'#f7f1fa',brightBlack:'#79747e',brightWhite:'#ffffff'};}
window.__thowiPaintTheme=function(){if(window.__thowiTerm&&window.__thowiTerm.fit)window.__thowiTerm.fit();var b=document.getElementById('themeToggle');if(b)b.innerHTML=document.documentElement.dataset.theme==='dark'?` + "`" + iconSun + "`" + `:` + "`" + iconMoon + "`" + `;termTheme();};
var t=document.getElementById('themeToggle');
if(t)t.addEventListener('click',function(){var n=document.documentElement.dataset.theme==='dark'?'light':'dark';document.documentElement.dataset.theme=n;try{localStorage.setItem('thowishell-theme',n)}catch(e){}window.__thowiPaintTheme();});
var m=document.getElementById('menuToggle'),scrim=document.getElementById('sidebarScrim');
if(m)m.addEventListener('click',function(){if(innerWidth<=760){document.body.classList.toggle('sidebar-open');if(scrim)scrim.classList.toggle('show',document.body.classList.contains('sidebar-open'));}else{document.body.classList.toggle('sidebar-hidden');}});
if(scrim)scrim.addEventListener('click',function(){document.body.classList.remove('sidebar-open');scrim.classList.remove('show');});
var rz=document.getElementById('sidebarResize');
if(rz){var SIDE_MIN=200,SIDE_MAX=420,SIDE_DEF=252;
var sideNow=function(){var w=parseInt(getComputedStyle(document.documentElement).getPropertyValue('--side'),10);return isNaN(w)?SIDE_DEF:w;};
var sideSet=function(w,save){w=Math.max(SIDE_MIN,Math.min(SIDE_MAX,Math.round(w)));document.documentElement.style.setProperty('--side',w+'px');rz.setAttribute('aria-valuenow',w);if(save){try{localStorage.setItem('thowishell-side',w)}catch(e){}}return w;};
rz.setAttribute('aria-valuenow',sideNow());
rz.addEventListener('pointerdown',function(e){if(innerWidth<=760||e.button!==0)return;e.preventDefault();rz.setPointerCapture(e.pointerId);document.body.classList.add('sidebar-resizing');
var move=function(ev){sideSet(ev.clientX,false);};
var up=function(ev){rz.removeEventListener('pointermove',move);rz.removeEventListener('pointerup',up);rz.removeEventListener('pointercancel',up);document.body.classList.remove('sidebar-resizing');sideSet(ev.clientX,true);if(window.__thowiTerm&&window.__thowiTerm.fit)window.__thowiTerm.fit();};
rz.addEventListener('pointermove',move);rz.addEventListener('pointerup',up);rz.addEventListener('pointercancel',up);});
rz.addEventListener('dblclick',function(){if(innerWidth<=760)return;sideSet(SIDE_DEF,false);try{localStorage.removeItem('thowishell-side')}catch(e){}if(window.__thowiTerm&&window.__thowiTerm.fit)window.__thowiTerm.fit();});
rz.addEventListener('keydown',function(e){if(innerWidth<=760)return;var d=e.key==='ArrowLeft'?-10:e.key==='ArrowRight'?10:0;if(!d)return;e.preventDefault();sideSet(sideNow()+d,true);if(window.__thowiTerm&&window.__thowiTerm.fit)window.__thowiTerm.fit();});}

window.__thowiPaintTheme();
})();</script>`

// modalJS: los formularios de crear viven en modal, no en la pagina.
// Boton con data-open-modal abre, X/clic fuera/Escape cierra, foco al
// primer campo. data-modal-open reabre tras un error de validacion.
const modalJS = `<script>(function(){
function openModal(id){var m=document.getElementById(id);if(!m)return;m.classList.add('open');var f=m.querySelector('input:not([type=hidden]),select,textarea');if(f)f.focus();}
function closeModal(m){if(m)m.classList.remove('open');}
document.addEventListener('click',function(e){
var o=e.target.closest?e.target.closest('[data-open-modal]'):null;
if(o){openModal(o.getAttribute('data-open-modal'));return;}
var c=e.target.closest?e.target.closest('[data-close-modal]'):null;
if(c){closeModal(c.closest('.backdrop'));return;}
if(e.target.classList&&e.target.classList.contains('backdrop'))closeModal(e.target);});
document.addEventListener('keydown',function(e){if(e.key==='Escape')document.querySelectorAll('.backdrop.open').forEach(closeModal);});
document.addEventListener('DOMContentLoaded',function(){document.querySelectorAll('[data-modal-open]').forEach(function(m){openModal(m.id);});});
})();</script>`

// modalHTML envuelve un formulario en el dialogo del kit, a todo el
// ancho de contenido. open=true lo muestra al cargar (error al enviar).
func modalHTML(id, title string, open bool, body string) string {
	openAttr := ""
	if open {
		openAttr = ` data-modal-open`
	}
	return `<div class="backdrop" id="` + id + `"` + openAttr + ` role="dialog" aria-modal="true" aria-label="` + html.EscapeString(title) + `"><div class="dialog">` +
		`<div class="dialog-head"><h3>` + html.EscapeString(title) + `</h3>` +
		`<button class="icon-btn" type="button" data-close-modal aria-label="Cerrar">` + iconX + `</button></div>` +
		body + `</div></div>`
}

// confirmJS: un solo dialogo Material reutilizable para acciones
// destructivas. Cada boton lleva data-confirm-* con accion, titulo,
// texto y etiqueta; el POST solo se envia al confirmar. Cerrar con X,
// clic fuera o Escape lo maneja modalJS y no ejecuta nada. Nunca se
// usa el confirm() del navegador.
const confirmJS = `<script>(function(){
var last=null;
document.addEventListener('click',function(e){
var b=e.target.closest?e.target.closest('[data-confirm-action]'):null;if(!b)return;
last=b;var d=document.getElementById('confirm-dialog');if(!d)return;
document.getElementById('confirm-title').textContent=b.getAttribute('data-confirm-title')||'Confirmar';
document.getElementById('confirm-text').textContent=b.getAttribute('data-confirm-text')||'';
document.getElementById('confirm-ok').textContent=b.getAttribute('data-confirm-label')||'Eliminar';
document.getElementById('confirm-form').action=b.getAttribute('data-confirm-action');
document.getElementById('confirm-ok').className='btn '+(b.getAttribute('data-confirm-class')||'danger');
d.classList.add('open');document.getElementById('confirm-cancel').focus();});
document.addEventListener('click',function(e){
if(e.target.closest&&e.target.closest('[data-close-modal]')&&last)last.focus();});
})();</script>`

func confirmDialogHTML(csrf string) string {
	return `<div class="backdrop" id="confirm-dialog" role="alertdialog" aria-modal="true" aria-labelledby="confirm-title" aria-describedby="confirm-text"><div class="dialog confirm">` +
		`<div class="dialog-head"><h3 id="confirm-title">Confirmar</h3>` +
		`<button class="icon-btn" type="button" data-close-modal aria-label="Cerrar">` + iconX + `</button></div>` +
		`<p class="confirm-text" id="confirm-text"></p>` +
		`<form method="post" id="confirm-form" style="margin:0">` +
		`<input type="hidden" name="_csrf" value="` + csrf + `">` +
		`<div class="dialog-actions"><button class="btn text" type="button" id="confirm-cancel" data-close-modal>Cancelar</button>` +
		`<button class="btn danger" type="submit" id="confirm-ok">Eliminar</button></div></form></div></div>`
}

// confirmButton: boton que abre el dialogo de confirmacion en vez de
// enviar el POST directo.
func confirmButton(action, title, text, label, icon, class string) string {
	return `<button class="btn ` + class + `" type="button" title="` + html.EscapeString(label) + `"` +
		` data-confirm-action="` + html.EscapeString(action) + `"` +
		` data-confirm-title="` + html.EscapeString(title) + `"` +
		` data-confirm-text="` + html.EscapeString(text) + `"` +
		` data-confirm-label="` + html.EscapeString(label) + `">` + icon + `</button>`
}

// Descripcion del proyecto para buscadores y tarjetas sociales. El
// panel es privado (noindex + robots.txt), pero login y paginas
// publicas describen bien el proyecto al compartir el enlace.
const siteDescription = "ThowiShell: terminal web resiliente y servidor MCP en un solo binario para Linux y Windows (ConPTY y PowerShell). Panel Material 3, OAuth 2.1, tuneles, secretos cifrados y enlaces de descarga."

var pageDescriptions = map[string]string{
	"Entrar":     siteDescription,
	"Terminal":   "Terminal web de ThowiShell: sesion persistente que sobrevive a desconexiones, en Linux y Windows.",
	"Tokens MCP": "Tokens MCP de ThowiShell para conectar agentes de IA por Bearer u OAuth 2.1.",
	"Tuneles":    "Tuneles Gradio de ThowiShell: publica un puerto local con una URL publica temporal.",
	"Secretos":   "Secretos cifrados de ThowiShell: la IA pide el dato sin verlo nunca.",
	"Descargas":  "Enlaces de descarga de ThowiShell: hasta 2 GiB, expiran en 24 horas.",
	"Procesos":   "Procesos en segundo plano de ThowiShell: iniciar, ver logs y detener.",
	"Metricas":   "Metricas en vivo de ThowiShell: CPU, RAM, disco y GPU.",
	"Conectar":   "Conecta Claude, Codex, Muse u otro cliente MCP a ThowiShell por OAuth o token.",
	"Autorizar":  "Autoriza un cliente MCP en ThowiShell (terminal web y servidor MCP).",
	"Secreto":    "Guarda un secreto cifrado en ThowiShell sin compartirlo con la IA.",
	"Subida":     "Sube un archivo a ThowiShell con un enlace temporal de un solo uso.",
	"Pregunta":   "Responde una pregunta de tu agente en ThowiShell.",
	"Descarga":   "Descarga un archivo compartido desde ThowiShell.",
}

func (a *app) pageHead(r *http.Request, title string, extra ...string) string {
	return a.pageHeadClass(r, title, "", extra...)
}

// pageHeadClass arma el <head> completo: titulo, descripcion, robots
// noindex (panel privado), favicons, manifest, Open Graph y Twitter
// card con el logo-512 en URL absoluta (APP_URL o host del request).
func (a *app) pageHeadClass(r *http.Request, title, class string, extra ...string) string {
	body := "<body>"
	if class != "" {
		body = `<body class="` + class + `">`
	}
	desc := pageDescriptions[title]
	if desc == "" {
		desc = siteDescription
	}
	origin := a.origin(r)
	fullTitle := title + " · ThowiShell"
	ogImage := origin + assetURL("logo-512.webp")
	canonical := ""
	if r.URL.Path == "/login" || r.URL.Path == "/" {
		canonical = `<link rel="canonical" href="` + html.EscapeString(origin+r.URL.Path) + `">`
	}
	return `<!doctype html><html lang="es"><head><meta charset="utf-8">` +
		`<meta name="viewport" content="width=device-width,initial-scale=1">` +
		`<meta name="theme-color" content="#6750a4">` + themeInit +
		`<title>` + html.EscapeString(fullTitle) + `</title>` +
		`<meta name="description" content="` + html.EscapeString(desc) + `">` +
		`<meta name="robots" content="noindex, nofollow">` + canonical +
		`<link rel="icon" href="` + assetURL("favicon.ico") + `" sizes="16x16 32x32 48x48">` +
		`<link rel="icon" type="image/png" sizes="32x32" href="` + assetURL("favicon-32.png") + `">` +
		`<link rel="icon" type="image/png" sizes="16x16" href="` + assetURL("favicon-16.png") + `">` +
		`<link rel="apple-touch-icon" sizes="180x180" href="` + assetURL("apple-touch-icon.png") + `">` +
		`<link rel="manifest" href="/site.webmanifest">` +
		`<meta property="og:type" content="website">` +
		`<meta property="og:site_name" content="ThowiShell">` +
		`<meta property="og:locale" content="es_MX">` +
		`<meta property="og:title" content="` + html.EscapeString(fullTitle) + `">` +
		`<meta property="og:description" content="` + html.EscapeString(desc) + `">` +
		`<meta property="og:url" content="` + html.EscapeString(origin+r.URL.Path) + `">` +
		`<meta property="og:image" content="` + html.EscapeString(ogImage) + `">` +
		`<meta property="og:image:width" content="512"><meta property="og:image:height" content="512">` +
		`<meta property="og:image:alt" content="Logo de ThowiShell: gatito morado en una concha abrazando una terminal">` +
		`<meta name="twitter:card" content="summary">` +
		`<meta name="twitter:title" content="` + html.EscapeString(fullTitle) + `">` +
		`<meta name="twitter:description" content="` + html.EscapeString(desc) + `">` +
		`<meta name="twitter:image" content="` + html.EscapeString(ogImage) + `">` +
		strings.Join(extra, "") +
		`<link rel="stylesheet" href="/assets/thowikit.css"><style>` + pageCSS + `</style></head>` + body
}

// jsonLD describe el proyecto como SoftwareApplication en el login,
// sin exponer ningun dato de la instancia.
func (a *app) jsonLD(r *http.Request) string {
	return `<script type="application/ld+json">{"@context":"https://schema.org","@type":"SoftwareApplication",` +
		`"name":"ThowiShell","applicationCategory":"DeveloperApplication","operatingSystem":"Linux, Windows",` +
		`"description":"` + siteDescription + `","url":"` + a.origin(r) + `/login",` +
		`"image":"` + a.origin(r) + assetURL("logo-512.webp") + `",` +
		`"author":{"@type":"Organization","name":"ThowiLabs"}}</script>`
}

// brandSized: logo + nombre; en el sidebar el CSS lo pone en su
// propia columna centrada y protagonista.
func brandSized(size int) string {
	px := strconv.Itoa(size)
	return `<div class="brand"><picture><source type="image/webp" srcset="` + assetURL("logo-512.webp") + `">` +
		`<img class="brand-mark" src="` + assetURL("logo-192.png") + `" width="` + px + `" height="` + px + `" alt="ThowiShell"></picture>` +
		`<div><strong>ThowiShell</strong><small>Terminal y MCP</small></div></div>`
}

func (a *app) nav(r *http.Request) string {
	type item struct{ href, icon, label string }
	items := []item{
		{"/", iconTerm, "Terminal"},
		{"/tokens", iconKey, "Tokens"},
		{"/tunnels", iconGlobe, "Tuneles"},
		{"/secrets", iconLock, "Secretos"},
		{"/downloads", iconDownload, "Descargas"},
		{"/processes", iconProcess, "Procesos"},
		{"/metrics", iconGauge, "Metricas"},
		{"/connect", iconPlug, "Conectar"},
	}
	title := "Terminal"
	var links strings.Builder
	for _, it := range items {
		active := ""
		if r.URL.Path == it.href {
			active = ` class="active"`
			title = it.label
		}
		links.WriteString(`<a href="` + it.href + `"` + active + `>` + it.icon + it.label + `</a>`)
	}
	return `<aside class="sidebar" id="sidebar">` + brandSized(120) +
		`<div class="nav-label">Panel</div><nav class="nav">` + links.String() + `</nav>` +
		`<div class="side-bottom"><div class="side-version">ThowiShell ` + displayVersion() + `</div><nav class="nav">` +
		`<button type="button" data-confirm-action="/logout" data-confirm-title="Cerrar sesion"` +
		` data-confirm-text="Se cerrara tu sesion en este navegador." data-confirm-label="Cerrar sesion"` +
		` data-confirm-class="">` + iconLogout + `Salir</button></nav></div><div class="sidebar-resize" id="sidebarResize" role="separator" aria-orientation="vertical" aria-label="Redimensionar barra lateral" aria-valuemin="200" aria-valuemax="420" aria-valuenow="252" tabindex="0" title="Arrastra para redimensionar"></div></aside>` +
		`<div class="sidebar-scrim" id="sidebarScrim"></div><div class="main">` +
		`<header class="topbar"><div class="top-left">` +
		`<button class="icon-btn" id="menuToggle" type="button" aria-label="Menu">` + iconMenu + `</button>` +
		`<div><div class="eyebrow">ThowiShell</div><div class="top-title">` + title + `</div></div></div>` +
		`<div class="top-actions"><button class="icon-btn" id="themeToggle" type="button" aria-label="Cambiar tema" title="Cambiar tema">` + iconMoon + `</button></div></header>` +
		themeJS + modalJS + confirmDialogHTML(a.csrfToken(r)) + confirmJS
}

// loginBrandHTML: columna protagonista del login y de las paginas
// publicas/autorizacion: logo grande centrado sobre degradado.
func loginBrandHTML() string {
	return `<div class="login-brand"><picture><source type="image/webp" srcset="` + assetURL("logo-512.webp") + `">` +
		`<img src="` + assetURL("logo-192.png") + `" width="168" height="168" alt="ThowiShell"></picture>` +
		`<strong>ThowiShell</strong><small>Terminal y MCP</small></div>`
}

// publicPage: tarjeta centrada tipo login para paginas sin sesion y
// autorizacion OAuth. inner va en la columna derecha.
func (a *app) publicPage(r *http.Request, title, inner string) string {
	return a.pageHeadClass(r, title, "login-page") +
		`<div class="login"><button class="icon-btn theme-corner" id="themeToggle" type="button" aria-label="Cambiar tema" title="Cambiar tema">` + iconMoon + `</button>` +
		`<div class="login-card">` + loginBrandHTML() +
		`<div class="login-form">` + inner + `</div></div></div>` + themeJS + `</body></html>`
}

func (a *app) renderLogin(w http.ResponseWriter, r *http.Request, next, errMsg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	b.WriteString(a.pageHeadClass(r, "Entrar", "login-page", a.jsonLD(r)))
	b.WriteString(`<div class="login"><button class="icon-btn theme-corner" id="themeToggle" type="button" aria-label="Cambiar tema" title="Cambiar tema">` + iconMoon + `</button>` +
		`<div class="login-card">` + loginBrandHTML() + `<div class="login-form"><h1>Entrar</h1>`)
	if errMsg != "" {
		b.WriteString(`<div class="err">` + html.EscapeString(errMsg) + `</div>`)
	}
	b.WriteString(`<form method="post" action="/login">` +
		`<input type="hidden" name="next" value="` + html.EscapeString(next) + `">` +
		`<label>Usuario</label><input name="user" autocomplete="username" required autofocus>` +
		`<label>Contrasena</label><input name="pass" type="password" autocomplete="current-password" required>` +
		`<button class="btn" type="submit" style="width:100%;justify-content:center">Entrar</button></form>`)
	b.WriteString(`</div></div></div>` + themeJS + `</body></html>`)
	_, _ = w.Write([]byte(b.String()))
}

func (a *app) terminalPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(a.pageHeadClass(r, "Terminal", "term-page") + a.nav(r) +
		`<main><div id="term"></div></main></div>` +
		`<link rel="stylesheet" href="/assets/xterm.css">` +
		`<script src="/assets/xterm.js"></script><script src="/assets/addon-fit.js"></script><script src="` + assetURL("terminal.js") + `"></script>` +
		`<script>window.__thowiTerm=ThowiTerminal.mount(document.getElementById('term'),{base:'/terminal',csrf:'` + a.csrfToken(r) + `'});if(window.__thowiPaintTheme)window.__thowiPaintTheme();</script>` +
		`</body></html>`))
}

func (a *app) tokensPage(w http.ResponseWriter, r *http.Request) {
	a.renderTokens(w, r, "")
}

func (a *app) renderTokens(w http.ResponseWriter, r *http.Request, fresh string) {
	tokens, _ := a.store.listMCPTokens()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	b.WriteString(a.pageHead(r, "Tokens MCP") + a.nav(r) + `<main>` +
		`<div class="page-head"><h1>Tokens MCP</h1>` +
		`<button class="btn" type="button" data-open-modal="modal-token">` + iconPlus + `Crear token</button></div>`)
	if fresh != "" {
		b.WriteString(`<div class="ok">Token nuevo, copialo ahora: <code>` + html.EscapeString(fresh) + `</code></div>`)
	}
	b.WriteString(modalHTML("modal-token", "Crear token", false,
		`<form method="post" action="/tokens">`+
			`<input type="hidden" name="_csrf" value="`+a.csrfToken(r)+`">`+
			`<label>Nombre</label><input name="name" placeholder="claude, codex, muse..." required>`+
			`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>`+
			`<button class="btn" type="submit">`+iconPlus+`Crear token</button></div></form>`))
	if len(tokens) > 0 {
		b.WriteString(`<div class="card"><table><tr><th>Nombre</th><th>Creado</th><th>Ultimo uso</th><th></th></tr>`)
		for _, t := range tokens {
			used := "—"
			if t.LastUsed.Valid {
				used = time.Unix(t.LastUsed.Int64, 0).Format("2006-01-02 15:04")
			}
			b.WriteString(`<tr><td>` + html.EscapeString(t.Name) + `</td><td>` +
				time.Unix(t.Created, 0).Format("2006-01-02 15:04") + `</td><td>` + used + `</td>` +
				`<td style="text-align:right">` + confirmButton("/tokens/"+strconv.FormatInt(t.ID, 10)+"/revoke",
				"Revocar token", "Se revocara el token \u00ab"+t.Name+"\u00bb y dejara de funcionar. No se puede recuperar.",
				"Revocar", iconTrash, "danger") + `</td></tr>`)
		}
		b.WriteString(`</table></div>`)
	} else {
		b.WriteString(`<div class="card muted">Sin tokens todavia.</div>`)
	}
	b.WriteString(`</main></body></html>`)
	_, _ = w.Write([]byte(b.String()))
}

func (a *app) createToken(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		name = "token"
	}
	tok, err := a.store.createMCPToken(name)
	if err != nil {
		http.Error(w, "error interno", http.StatusInternalServerError)
		return
	}
	a.renderTokens(w, r, tok)
}

func (a *app) revokeToken(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	a.store.revokeMCPToken(id)
	http.Redirect(w, r, "/tokens", http.StatusSeeOther)
}

func (a *app) connectPage(w http.ResponseWriter, r *http.Request) {
	origin := a.origin(r)
	mcpURL := origin + "/mcp"
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	body := a.pageHead(r, "Conectar") + a.nav(r) + `<main><h1>Conectar un agente</h1>` +
		`<div class="card"><h2>Endpoint MCP</h2><pre>` + html.EscapeString(mcpURL) + `</pre>` +
		`<p class="muted">OAuth 2.1 con registro dinamico y PKCE, o token Bearer desde la pestana Tokens.</p></div>` +
		`<div class="card"><h2>Claude / Muse</h2><pre>` + html.EscapeString(fmt.Sprintf(
		"claude mcp add --transport http thowishell %s", mcpURL)) + `</pre></div>` +
		`<div class="card"><h2>Codex</h2><pre>` + html.EscapeString(fmt.Sprintf(
		"[mcp_servers.thowishell]\nurl = %q\nbearer_token_env_var = \"THOWISHELL_TOKEN\"", mcpURL)) + `</pre></div>` +
		`<div class="card"><h2>Con token</h2><pre>` + html.EscapeString(fmt.Sprintf(
		"curl %s -H \"Authorization: Bearer TU_TOKEN\" -H \"Content-Type: application/json\" \\\n  -d '{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/list\"}'", mcpURL)) + `</pre></div>` +
		`</main></body></html>`
	_, _ = w.Write([]byte(body))
}
