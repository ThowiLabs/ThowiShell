/* ThowiShell · Skills: arbol de archivos y modal unico de archivo
   estilo GitHub (pestanas Visualizar / Editar), subida/importacion
   por fetch (CSRF en cabecera para que el servidor aplique el tope
   de cuerpo antes de parsear). Los modales y la confirmacion
   Material son los del panel; nunca confirm() nativo. */
(function(){
'use strict';
function $(id){return document.getElementById(id);}
function abrir(id){var m=$(id);if(!m)return;m.classList.add('open');var f=m.querySelector('input:not([type=hidden]),textarea');if(f)f.focus();}
function titulo(id,texto){var m=$(id);if(m){var h=m.querySelector('h3');if(h)h.textContent=texto;}}
function errorEn(id,msg){var e=$(id);if(!e)return;e.textContent=msg||'';e.hidden=!msg;}
function mostrarError(msg){$('skill-preview-body').textContent=msg;titulo('modal-skill-vista','Error');abrir('modal-skill-vista');}

var formArchivo=$('skill-file-form');
var modalArchivo=$('modal-skill-archivo');
function esMd(ruta){return /\.md$/i.test(ruta||'');}

/* Estado del modal de archivo: base/baseRuta es lo ultimo guardado
   (o lo cargado); si el formulario difiere hay cambios sin guardar
   y cerrar pide confirmacion Material. Tras guardar, la base se
   actualiza y se puede volver a Visualizar o cerrar sin aviso. */
var estado={crear:false,nombre:'',ruta:'',base:'',baseRuta:'',
  editable:true,razon:'',modo:'ver',guardando:false,recargar:false};
var vistaToken=0;
var pendienteDescartar=false;

function contenido(){return $('skill-file-content').value;}
function rutaActual(){return $('skill-file-path').value;}
function hayCambios(){
  return modalArchivo.classList.contains('open')&&
    (contenido()!==estado.base||rutaActual()!==estado.baseRuta);
}
function csrfArchivo(){return formArchivo.querySelector('[name=_csrf]').value;}

function renderVista(){
  var vista=$('skill-file-view');
  var token=++vistaToken;
  if(!estado.editable){
    vista.textContent=estado.razon||'No editable en el panel.';
    return;
  }
  var texto=contenido();
  if(esMd(rutaActual())){
    var datos=new FormData();
    datos.append('_csrf',csrfArchivo());
    datos.append('content',texto);
    fetch('/modules/skills/preview',{method:'POST',body:datos,credentials:'same-origin'})
      .then(function(r){if(!r.ok)throw new Error('vista');return r.text();})
      .then(function(html){if(token===vistaToken)vista.innerHTML=html;})
      .catch(function(){
        if(token!==vistaToken)return;
        vista.innerHTML='';
        var pre=document.createElement('pre');
        pre.className='skill-code';pre.textContent=texto;
        vista.appendChild(pre);
      });
  }else{
    vista.innerHTML='';
    var pre=document.createElement('pre');
    pre.className='skill-code';pre.textContent=texto;
    vista.appendChild(pre);
  }
}

function setModo(modo){
  estado.modo=modo;
  var ver=modo==='ver';
  $('skill-tab-ver').classList.toggle('activa',ver);
  $('skill-tab-ver').setAttribute('aria-selected',ver?'true':'false');
  $('skill-tab-editar').classList.toggle('activa',!ver);
  $('skill-tab-editar').setAttribute('aria-selected',ver?'false':'true');
  $('skill-tab-editar').disabled=!estado.editable;
  $('skill-file-view').hidden=!ver;
  $('skill-file-edit').hidden=ver;
  $('skill-file-save').hidden=ver||!estado.editable;
  if(ver)renderVista();
  else if(estado.editable)$('skill-file-content').focus();
}

function prepararArchivo(crear,nombre,ruta,texto,editable,razon,modo){
  estado={crear:crear,nombre:nombre,ruta:ruta,base:texto||'',
    baseRuta:ruta,editable:editable,razon:razon||'',modo:modo,
    guardando:false,recargar:false};
  formArchivo.action=crear?'/modules/skills/file/create':'/modules/skills/file/update';
  $('skill-file-name').value=nombre;
  var p=$('skill-file-path');p.value=ruta;p.readOnly=!crear;
  var c=$('skill-file-content');c.value=texto||'';c.readOnly=!editable;
  $('skill-file-save').disabled=false;
  errorEn('skill-file-error','');
  $('skill-file-ok').hidden=true;
  titulo('modal-skill-archivo',crear?'Nuevo archivo':ruta);
  modalArchivo.classList.add('open');
  setModo(modo);
}

function abrirArchivo(nombre,ruta){
  fetch('/modules/skills/file?name='+encodeURIComponent(nombre)+'&path='+encodeURIComponent(ruta),{credentials:'same-origin'})
    .then(function(r){if(!r.ok)throw new Error('No se pudo abrir el archivo');return r.json();})
    .then(function(d){
      prepararArchivo(false,nombre,ruta,d.content||'',!!d.editable,d.reason||'','ver');
    })
    .catch(function(err){mostrarError(err.message);});
}

/* Guardar por fetch sin salir del modal: al confirmar el servidor,
   la base pasa a ser lo guardado (ya no hay cambios pendientes). */
formArchivo.addEventListener('submit',function(e){
  e.preventDefault();
  if(estado.guardando||!estado.editable)return;
  if(!formArchivo.reportValidity())return;
  estado.guardando=true;
  var boton=$('skill-file-save');boton.disabled=true;
  errorEn('skill-file-error','');
  $('skill-file-ok').hidden=true;
  fetch(formArchivo.action,{method:'POST',body:new FormData(formArchivo),
    credentials:'same-origin',headers:{'Accept':'application/json'}})
    .then(function(r){
      return r.json().catch(function(){return{};}).then(function(d){
        if(!r.ok)throw new Error(d.error||'No se pudo guardar');
        return d;
      });
    })
    .then(function(){
      estado.crear=false;
      estado.ruta=rutaActual();
      estado.base=contenido();
      estado.baseRuta=rutaActual();
      estado.recargar=true;
      formArchivo.action='/modules/skills/file/update';
      $('skill-file-path').readOnly=true;
      titulo('modal-skill-archivo',estado.ruta);
      $('skill-file-ok').hidden=false;
    })
    .catch(function(err){errorEn('skill-file-error',err.message);})
    .then(function(){estado.guardando=false;boton.disabled=false;});
});
$('skill-file-content').addEventListener('input',function(){
  $('skill-file-ok').hidden=true;
});
$('skill-file-path').addEventListener('input',function(){
  $('skill-file-ok').hidden=true;
});
document.querySelectorAll('[data-skill-tab]').forEach(function(tab){
  tab.addEventListener('click',function(){
    if(tab.disabled)return;
    setModo(tab.getAttribute('data-skill-tab'));
  });
});

/* Cerrar el modal de archivo: sin cambios cierra directo; con
   cambios sin guardar pide la confirmacion Material generica del
   panel (X, Cancelar, clic fuera y Escape pasan por aqui, en fase
   de captura para adelantarse al cierre generico de app.js). */
function cerrarArchivo(){
  pendienteDescartar=false;
  modalArchivo.classList.remove('open');
  if(estado.recargar)location.reload();
}
function pedirConfirmacionCerrar(){
  var d=$('confirm-dialog');
  if(!d){cerrarArchivo();return;}
  pendienteDescartar=true;
  $('confirm-title').textContent='Cerrar sin guardar';
  $('confirm-text').textContent='Hay cambios sin guardar en '+
    (rutaActual()||'el archivo')+'. Se perderan si cierras.';
  var ok=$('confirm-ok');
  ok.textContent='Cerrar sin guardar';
  ok.className='btn danger';
  d.classList.add('open');
  $('confirm-cancel').focus();
}
function intentarCerrarArchivo(){
  if(hayCambios())pedirConfirmacionCerrar();
  else cerrarArchivo();
}
document.addEventListener('click',function(e){
  var destino=e.target;
  if(!destino.closest)return;
  /* Otra confirmacion (borrar...) sustituye a la de descartar. */
  if(destino.closest('[data-confirm-action]')){pendienteDescartar=false;return;}
  var confirmacion=$('confirm-dialog');
  if(pendienteDescartar&&confirmacion&&confirmacion.classList.contains('open')){
    if(destino.closest('#confirm-ok')){
      e.preventDefault();e.stopPropagation();
      confirmacion.classList.remove('open');
      cerrarArchivo();
      return;
    }
    if(destino===confirmacion||destino.closest('[data-close-modal]')){
      /* Cancelar/X/clic fuera de la confirmacion: se queda el
         editor con sus cambios; app.js cierra solo el dialogo. */
      pendienteDescartar=false;
      return;
    }
    return;
  }
  if(!modalArchivo.classList.contains('open'))return;
  if(destino===modalArchivo||
     (destino.closest('[data-close-modal]')&&modalArchivo.contains(destino))){
    e.preventDefault();e.stopPropagation();
    intentarCerrarArchivo();
  }
},true);
document.addEventListener('submit',function(e){
  if(pendienteDescartar&&e.target.id==='confirm-form'){
    e.preventDefault();e.stopPropagation();
    $('confirm-dialog').classList.remove('open');
    cerrarArchivo();
  }
},true);
document.addEventListener('keydown',function(e){
  if(e.key!=='Escape')return;
  var confirmacion=$('confirm-dialog');
  if(pendienteDescartar&&confirmacion&&confirmacion.classList.contains('open')){
    /* Escape solo cierra la confirmacion, no el editor. */
    e.preventDefault();e.stopPropagation();
    pendienteDescartar=false;
    confirmacion.classList.remove('open');
    $('skill-file-content').focus();
    return;
  }
  if(modalArchivo.classList.contains('open')){
    e.preventDefault();e.stopPropagation();
    intentarCerrarArchivo();
  }
},true);

document.addEventListener('click',function(e){
  /* Acciones dentro del summary de una carpeta (incluido el boton
     de confirmacion Material): no plegar/desplegar al pulsarlas. */
  if(e.target.closest&&e.target.closest('.skill-dir>summary')&&e.target.closest('button,a'))e.preventDefault();
  var b=e.target.closest?e.target.closest('[data-skill-new-file],[data-skill-new-dir],[data-skill-upload],[data-skill-open],[data-skill-rename]'):null;
  if(!b)return;
  /* Botones dentro del summary de una carpeta: no plegar/desplegar. */
  e.preventDefault();
  var nombre=b.getAttribute('data-skill-name');
  var dir=b.getAttribute('data-skill-dir')||'';
  var ruta=b.getAttribute('data-skill-path')||'';
  if(b.hasAttribute('data-skill-new-file')){
    prepararArchivo(true,nombre,dir?dir+'/':'','',true,'','editar');
  }else if(b.hasAttribute('data-skill-new-dir')){
    $('skill-dir-name').value=nombre;
    $('skill-dir-path').value=dir?dir+'/':'';
    abrir('modal-skill-carpeta');
  }else if(b.hasAttribute('data-skill-upload')){
    $('skill-upload-name').value=nombre;
    $('skill-upload-dir').value=dir;
    abrir('modal-skill-subir');
  }else if(b.hasAttribute('data-skill-rename')){
    var esDir=b.getAttribute('data-skill-kind')==='dir';
    $('skill-rename-form').action=esDir?'/modules/skills/dir/rename':'/modules/skills/file/rename';
    $('skill-rename-name').value=nombre;
    $('skill-rename-path').value=ruta;
    $('skill-rename-new').value=ruta;
    abrir('modal-skill-renombrar');
  }else if(b.hasAttribute('data-skill-open')){
    abrirArchivo(nombre,ruta);
  }
});

/* Subir archivo e importar zip: fetch con CSRF en cabecera; el
   error se muestra en el modal sin perder el archivo elegido. */
document.querySelectorAll('[data-skill-upload-form]').forEach(function(form){
  form.addEventListener('submit',function(e){
    e.preventDefault();
    var err=form.querySelector('.skill-error');
    var csrf=form.querySelector('[name=_csrf]').value;
    var boton=form.querySelector('[type=submit]');
    boton.disabled=true;
    fetch(form.action,{method:'POST',body:new FormData(form),credentials:'same-origin',
      headers:{'X-CSRF-TOKEN':csrf}})
      .then(function(r){return r.json().catch(function(){return{};}).then(function(d){
        if(!r.ok)throw new Error(d.error||'La subida fallo');
        return d;
      });})
      .then(function(d){
        var destino='/modules/skills';
        var nombre=d.name||(form.querySelector('[name=name]')||{}).value;
        if(nombre)destino+='?skill='+encodeURIComponent(nombre);
        location.href=destino;
      })
      .catch(function(ex){
        boton.disabled=false;
        if(err){err.textContent=ex.message;err.hidden=false;}
      });
  });
});
})();
