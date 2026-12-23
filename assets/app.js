/* ThowiShell · JS compartido del panel: tema, sidebar
   redimensionable, modales de crear y confirmacion Material. */
(function(){
function termTheme(){var lista=window.__thowiTerms&&window.__thowiTerms.length?window.__thowiTerms:(window.__thowiTerm?[window.__thowiTerm]:[]);if(!lista.length)return;var d=document.documentElement.dataset.theme==='dark';
var tema=d?{background:'#141218',foreground:'#e6e0e9',cursor:'#d0bcff',cursorAccent:'#141218',selectionBackground:'rgba(208,188,255,.35)',black:'#211f26',red:'#ffb4ab',green:'#a5d68c',yellow:'#f2ca63',blue:'#d0bcff',magenta:'#efb8c8',cyan:'#a8c7fa',white:'#e6e0e9',brightBlack:'#938f99',brightWhite:'#ffffff'}:{background:'#fdf7ff',foreground:'#1d1b20',cursor:'#6750a4',cursorAccent:'#fdf7ff',selectionBackground:'rgba(103,80,164,.30)',black:'#1d1b20',red:'#ba1a1a',green:'#386a20',yellow:'#785900',blue:'#6750a4',magenta:'#7d5260',cyan:'#00639b',white:'#f7f1fa',brightBlack:'#79747e',brightWhite:'#ffffff'};lista.forEach(function(t){if(t.term)t.term.options.theme=tema;});}
window.__thowiPaintTheme=function(){if(window.__thowiTerm&&window.__thowiTerm.fit)window.__thowiTerm.fit();var b=document.getElementById('themeToggle');if(b)b.innerHTML=document.documentElement.dataset.theme==='dark'?`<svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="4"/><path d="M12 2v2m0 16v2M4.9 4.9l1.4 1.4m11.4 11.4 1.4 1.4M2 12h2m16 0h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/></svg>`:`<svg viewBox="0 0 24 24"><path d="M20.5 15.5A8.5 8.5 0 0 1 8.5 3.5 8.5 8.5 0 1 0 20.5 15.5Z"/></svg>`;termTheme();};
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
})();

(function(){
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
})();

(function(){
var last=null;
document.addEventListener('click',function(e){
var b=e.target.closest?e.target.closest('[data-confirm-action]'):null;if(!b)return;
last=b;var d=document.getElementById('confirm-dialog');if(!d)return;
document.getElementById('confirm-title').textContent=b.getAttribute('data-confirm-title')||'Confirmar';
document.getElementById('confirm-text').textContent=b.getAttribute('data-confirm-text')||'';
document.getElementById('confirm-ok').textContent=b.getAttribute('data-confirm-label')||'Eliminar';
document.getElementById('confirm-form').action=b.getAttribute('data-confirm-action');
var cc=document.getElementById('confirm-client');if(cc)cc.value=b.getAttribute('data-confirm-client')||'';
document.getElementById('confirm-ok').className='btn '+(b.getAttribute('data-confirm-class')||'danger');
d.classList.add('open');document.getElementById('confirm-cancel').focus();});
document.addEventListener('click',function(e){
if(e.target.closest&&e.target.closest('[data-close-modal]')&&last)last.focus();});
// Formularios que piden confirmacion antes de enviar (ej. cambiar
// contrasena): el POST lleva los campos del formulario, no el del
// dialogo generico. Al confirmar se envia el formulario original.
var pendingForm=null;
document.addEventListener('submit',function(e){
var f=e.target.closest?e.target.closest('form[data-confirm-submit]'):null;
if(!f||f.dataset.confirmed)return;
e.preventDefault();
if(!f.reportValidity())return;
pendingForm=f;last=f.querySelector('[type=submit]');
var d=document.getElementById('confirm-dialog');if(!d)return;
document.getElementById('confirm-title').textContent=f.getAttribute('data-confirm-title')||'Confirmar';
document.getElementById('confirm-text').textContent=f.getAttribute('data-confirm-text')||'';
var ok=document.getElementById('confirm-ok');
ok.textContent=f.getAttribute('data-confirm-label')||'Confirmar';
ok.className='btn '+(f.getAttribute('data-confirm-class')||'');
d.classList.add('open');document.getElementById('confirm-cancel').focus();});
document.addEventListener('click',function(e){
if(!pendingForm)return;
var ok=e.target.closest?e.target.closest('#confirm-ok'):null;
if(!ok)return;
e.preventDefault();
var f=pendingForm;pendingForm=null;
document.getElementById('confirm-dialog').classList.remove('open');
f.dataset.confirmed='1';f.requestSubmit();});
})();

// Copiar al portapapeles: navigator.clipboard solo existe en
// contexto seguro (https o localhost); en el panel por http://IP
// de LAN no existe y el boton no hacia nada. Fallback con textarea
// temporal + execCommand, y feedback visual en el boton.
(function(){
var check='<svg viewBox="0 0 24 24"><path d="m4 12.5 5 5L20 6.5"/></svg>';
function feedback(btn,ok,text){
  var old=btn.innerHTML;
  btn.innerHTML=ok?check+'Copiado':'No se pudo copiar';
  btn.disabled=true;
  setTimeout(function(){btn.innerHTML=old;btn.disabled=false;},1600);
  if(!ok){window.prompt('Copia la URL:',text);}
}
function fallback(text){
  var ta=document.createElement('textarea');
  ta.value=text;ta.setAttribute('readonly','');
  ta.style.position='fixed';ta.style.opacity='0';
  document.body.appendChild(ta);ta.select();ta.setSelectionRange(0,text.length);
  var ok=false;
  try{ok=document.execCommand('copy');}catch(e){}
  document.body.removeChild(ta);
  return ok;
}
document.addEventListener('click',function(e){
  var b=e.target.closest?e.target.closest('[data-copy]'):null;
  if(!b)return;
  var text=b.getAttribute('data-copy');
  if(navigator.clipboard&&window.isSecureContext){
    navigator.clipboard.writeText(text).then(function(){feedback(b,true,text);},
      function(){feedback(b,fallback(text),text);});
  }else{
    feedback(b,fallback(text),text);
  }
});
})();

// Dropdown de usuario en la topbar: avatar con inicial, Cuenta y
// Cerrar sesion. Cierra con clic fuera, Escape y al elegir opcion;
// flechas recorren las opciones.
(function(){
var btn=document.getElementById('userMenuToggle'),menu=document.getElementById('userMenu');
if(!btn||!menu)return;
var items=function(){return Array.prototype.slice.call(menu.querySelectorAll('[role="menuitem"]'));};
function setOpen(open,focus){
  menu.hidden=!open;
  btn.setAttribute('aria-expanded',open?'true':'false');
  if(open&&focus){var it=items();if(it.length)it[focus==='last'?it.length-1:0].focus();}
}
function isOpen(){return !menu.hidden;}
btn.addEventListener('click',function(){setOpen(!isOpen());});
btn.addEventListener('keydown',function(e){
  if(e.key==='ArrowDown'||e.key==='ArrowUp'){e.preventDefault();setOpen(true,e.key==='ArrowUp'?'last':'first');}
});
menu.addEventListener('click',function(e){
  if(e.target.closest&&e.target.closest('[role="menuitem"]'))setOpen(false);
});
document.addEventListener('click',function(e){
  if(isOpen()&&!e.target.closest('.user-menu'))setOpen(false);
});
document.addEventListener('keydown',function(e){
  if(!isOpen())return;
  if(e.key==='Escape'){e.preventDefault();setOpen(false);btn.focus();return;}
  var it=items(),i=it.indexOf(document.activeElement);
  if(e.key==='ArrowDown'||e.key==='ArrowUp'){
    e.preventDefault();
    var n=e.key==='ArrowDown'?(i+1)%it.length:(i-1+it.length)%it.length;
    it[n].focus();
  }else if(e.key==='Home'){e.preventDefault();it[0].focus();}
  else if(e.key==='End'){e.preventDefault();it[it.length-1].focus();}
  else if(e.key==='Tab'){setOpen(false);}
});
})();
