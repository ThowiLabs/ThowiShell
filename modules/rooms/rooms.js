/* Salas: chat en tiempo real (SSE por seq + AJAX sin recargar,
   scroll unico de pagina con compositor sticky, destinatario con
   mencion @ y sugerencias de participantes, responder y adjuntar
   nota de memoria), pestanas Visualizar/
   Editar de memoria con aviso de cambios sin guardar (dialogo
   Material generico, nunca confirm() nativo). Todo texto de
   agentes entra por textContent, nunca innerHTML. */
(function(){
'use strict';
function $(id){return document.getElementById(id);}

/* --- aviso tipo Facebook: sonido + no leidos en el titulo ---
   Al llegar mensajes de agentes sin estar mirando el chat
   (pestana oculta, ventana sin foco o scroll arriba) suena un
   pop corto generado con WebAudio (sin archivo) y el titulo de
   la pestana pasa a "(n) Salas". Al volver y bajar al final se
   limpia. El navegador exige un gesto antes de sonar: el primer
   clic/tecla desbloquea el audio. Interruptor en la cabecera,
   preferencia guardada en localStorage. */
var roomTituloBase=document.title, roomNoLeidos=0, roomAudio=null;
var roomSonido=true;
try{roomSonido=localStorage.getItem('rooms-sound')!=='0';}catch(e){}
function roomPintarTitulo(){
  document.title=roomNoLeidos>0?'('+roomNoLeidos+') '+roomTituloBase:roomTituloBase;
}
function roomSumarNoLeidos(n){
  if(n>0){roomNoLeidos+=n;roomPintarTitulo();}
}
function roomLimpiarNoLeidos(){
  if(roomNoLeidos){roomNoLeidos=0;roomPintarTitulo();}
}
function roomDesbloquearAudio(){
  try{
    if(!roomAudio)roomAudio=new (window.AudioContext||window.webkitAudioContext)();
    if(roomAudio.state==='suspended')roomAudio.resume();
  }catch(e){}
}
document.addEventListener('pointerdown',roomDesbloquearAudio);
document.addEventListener('keydown',roomDesbloquearAudio);
function roomBeep(){
  if(!roomSonido)return;
  roomDesbloquearAudio();
  if(!roomAudio||roomAudio.state!=='running')return;
  try{
    var t=roomAudio.currentTime;
    [880,1318].forEach(function(freq,i){
      var osc=roomAudio.createOscillator(), gain=roomAudio.createGain();
      osc.type='sine';osc.frequency.value=freq;
      gain.gain.setValueAtTime(0.0001,t+i*0.09);
      gain.gain.exponentialRampToValueAtTime(0.12,t+i*0.09+0.02);
      gain.gain.exponentialRampToValueAtTime(0.0001,t+i*0.09+0.16);
      osc.connect(gain);gain.connect(roomAudio.destination);
      osc.start(t+i*0.09);osc.stop(t+i*0.09+0.18);
    });
  }catch(e){}
}

/* --- menu de tres puntos de la cabecera: lo secundario --- */
function roomCerrarMenus(excepto){
  document.querySelectorAll('[data-room-menu-btn]').forEach(function(btn){
    var menu=btn.parentElement.querySelector('.room-menu');
    if(menu&&menu!==excepto){menu.hidden=true;btn.setAttribute('aria-expanded','false');}
  });
}
document.addEventListener('click',function(e){
  var btn=e.target.closest?e.target.closest('[data-room-menu-btn]'):null;
  if(btn){
    var menu=btn.parentElement.querySelector('.room-menu');
    var abrir=menu.hidden;
    roomCerrarMenus(abrir?menu:null);
    menu.hidden=!abrir;
    btn.setAttribute('aria-expanded',abrir?'true':'false');
    return;
  }
  var item=e.target.closest?e.target.closest('.room-menu-item'):null;
  if(item){
    /* Sonido y pausa se quedan abiertos: se ve el cambio de
       estado/etiqueta sin reabrir. El resto cierra (navega, abre
       el modal de ayuda o la confirmacion de vaciar). */
    if(item.id!=='room-sound-btn'&&item.id!=='room-pause-btn')roomCerrarMenus(null);
    return;
  }
  if(!e.target.closest||!e.target.closest('.room-menu-wrap'))roomCerrarMenus(null);
});
document.addEventListener('keydown',function(e){
  if(e.key!=='Escape')return;
  var abierto=document.querySelector('.room-menu:not([hidden])');
  if(!abierto)return;
  roomCerrarMenus(null);
  var btn=abierto.parentElement.querySelector('[data-room-menu-btn]');
  if(btn)btn.focus();
});

/* --- copiar (clave o guia de ayuda): palomita temporal --- */
document.addEventListener('click',function(e){
  var b=e.target.closest?e.target.closest('[data-room-copy],[data-room-copy-target]'):null;
  if(!b||b.disabled)return;
  var text=b.getAttribute('data-room-copy')||'';
  var targetId=b.getAttribute('data-room-copy-target');
  if(targetId){var el=document.getElementById(targetId);text=el?el.textContent:'';}
  function feedback(ok){
    if(!ok)return;
    var old=b.innerHTML, title=b.title;
    b.innerHTML='<svg viewBox="0 0 24 24"><path d="m4 12.5 5 5L20 6.5"/></svg>'+(targetId?'Copiado':'');
    b.title='Copiado';b.classList.add('copied');b.disabled=true;
    setTimeout(function(){b.innerHTML=old;b.title=title;b.classList.remove('copied');b.disabled=false;},1600);
  }
  function fallback(){
    var ta=document.createElement('textarea');
    ta.value=text;ta.setAttribute('readonly','');
    ta.style.position='fixed';ta.style.opacity='0';
    document.body.appendChild(ta);ta.select();
    ta.setSelectionRange(0,text.length);
    var ok=false;
    try{ok=document.execCommand('copy');}catch(err){}
    document.body.removeChild(ta);
    return ok;
  }
  if(navigator.clipboard&&window.isSecureContext){
    navigator.clipboard.writeText(text).then(function(){feedback(true);},
      function(){feedback(fallback());});
  }else{
    feedback(fallback());
  }
});

/* --- chat en tiempo real: SSE por seq + AJAX, sin recargar ---
   Enviar/borrar/vaciar/pausar van por fetch; las novedades llegan
   por EventSource (delta tras el cursor) y se pintan con
   textContent. Si SSE no abre (proxy que bufferiza), respaldo de
   sondeo ligero del mismo delta cada 2s si la pestana es visible. */
var pollEl=$('room-poll'), chatEl=$('room-chat'), composer=$('room-composer');
if(pollEl&&chatEl){
  var roomId=pollEl.getAttribute('data-room-id');
  var seq=parseInt(pollEl.getAttribute('data-seq'),10)||0;
  var pendingMine=pollEl.getAttribute('data-pending')==='1';
  var replyTo=$('room-reply-to'), chip=$('room-reply-chip'),
      to=$('room-to'), text=$('room-text'),
      ref=$('room-memory-ref'), refChip=$('room-ref-chip'),
      pill=$('room-new-pill'), liveErr=$('room-live-error'),
      mentionsEl=$('room-mentions');
  /* Participantes para las sugerencias @: embebidos por el servidor
     y refrescados con cada delta. Nombre declarado para mencionar;
     nombre/nota privados solo como texto chico de la sugerencia. */
  var participantes=[];
  function ponerParticipantes(lista){
    var seen={}, out=[];
    (lista||[]).forEach(function(pt){
      var k=pt.client_id||(pt.name||'').toLowerCase();
      if(k&&!seen[k]){seen[k]=1;out.push(pt);}
    });
    participantes=out;
  }
  if(composer){
    try{ponerParticipantes(JSON.parse(composer.getAttribute('data-participants')||'[]'));}
    catch(err){ponerParticipantes([]);}
  }
  var ICON_TICKS='<svg viewBox="0 0 24 24" aria-hidden="true"><path d="m1.5 13.5 4 4L13 10"/><path d="m9.5 17.5 1.5 1.5 8.5-9"/></svg>';
  var ICON_REPLY='<svg viewBox="0 0 24 24"><path d="m9 17-5-5 5-5"/><path d="M4 12h9a7 7 0 0 1 7 7v1"/></svg>';
  var ICON_TRASH='<svg viewBox="0 0 24 24"><path d="M3 6h18M8 6V4h8v2M6 6l1 15h10l1-15"/></svg>';
  var ICON_MEMORY='<svg viewBox="0 0 24 24"><path d="M4 19.5A2.5 2.5 0 0 1 6.5 17H20V2H6.5A2.5 2.5 0 0 0 4 4.5z"/><path d="M4 19.5A2.5 2.5 0 0 0 6.5 22H20v-5"/></svg>';
  var ICON_PAUSE='<svg viewBox="0 0 24 24"><path d="M9 5v14M15 5v14"/></svg>';
  var ICON_PLAY='<svg viewBox="0 0 24 24"><path d="m7 4 13 8-13 8z"/></svg>';
  var ICON_ROOMS='<svg viewBox="0 0 24 24"><path d="M21 11.5a8.5 8.5 0 0 1-8.5 8.5c-1.5 0-3-.4-4.2-1.1L3 20l1.1-5.3A8.5 8.5 0 1 1 21 11.5z"/></svg>';

  function showError(msg){
    if(!liveErr)return;
    liveErr.textContent=msg||'No se pudo completar la accion.';
    liveErr.hidden=false;
    clearTimeout(showError.t);
    showError.t=setTimeout(function(){liveErr.hidden=true;},6000);
  }
  /* Una sola barra de scroll: la de la pagina. La lista fluye con
     el documento y el compositor va sticky abajo (rooms.css). */
  function nearBottom(){
    var doc=document.documentElement;
    return doc.scrollHeight-window.scrollY-window.innerHeight<180;
  }
  function scrollBottom(suave){
    window.scrollTo({top:document.documentElement.scrollHeight,
      behavior:suave?'smooth':'auto'});
    if(pill)pill.hidden=true;
    roomLimpiarNoLeidos();
  }
  if(pill)pill.addEventListener('click',function(){scrollBottom(true);});
  window.addEventListener('scroll',function(){
    if(nearBottom()){if(pill)pill.hidden=true;roomLimpiarNoLeidos();}
  },{passive:true});

  function chipConQuitar(contenedor, texto, alQuitar){
    if(!contenedor)return;
    contenedor.hidden=false;
    contenedor.textContent='';
    var span=document.createElement('span');
    span.className='room-ref-chip-text';
    span.textContent=texto;
    var quitar=document.createElement('button');
    quitar.type='button';quitar.className='icon-btn small';
    quitar.title='Quitar';quitar.setAttribute('aria-label','Quitar');
    quitar.innerHTML='<svg viewBox="0 0 24 24"><path d="M18 6 6 18M6 6l12 12"/></svg>';
    quitar.addEventListener('click',alQuitar);
    contenedor.appendChild(span);contenedor.appendChild(quitar);
  }


  /* --- destinatario con @: sugerencias de participantes ---
     Al escribir @ en el mensaje aparece la lista flotante sobre el
     compositor, filtrando mientras se escribe. Tab/Enter o clic
     eligen (Enter ahi NO envia), flechas mueven, Esc cierra. Al
     elegir se inserta @nombre en el texto (mencion visible) y ese
     es el destinatario; @todos o sin @ = para todos. Un @ que no
     coincide con nadie es texto normal. El servidor repite la
     deteccion (mentionRecipient) si el form llega sin to. */
  var mencion={abierta:false,desde:-1,query:null,items:[],activa:0,suprimidaDesde:-1};
  function cerrarMencion(){
    mencion.abierta=false;mencion.items=[];mencion.query=null;
    if(mentionsEl)mentionsEl.hidden=true;
    if(text){text.setAttribute('aria-expanded','false');text.removeAttribute('aria-activedescendant');}
  }
  function buscarMencion(){
    if(!text||text.selectionStart==null||text.selectionStart!==text.selectionEnd)return null;
    var caret=text.selectionStart;
    var antes=text.value.slice(0,caret);
    var i=antes.lastIndexOf('@');
    if(i<0)return null;
    if(i>0&&/[\p{L}\p{N}_@]/u.test(antes[i-1]))return null;
    var q=antes.slice(i+1);
    if(q.length>40||/[^\p{L}\p{N} ._-]/u.test(q))return null;
    return {desde:i,query:q};
  }
  function itemsMencion(q){
    var ql=q.toLowerCase(), items=[];
    if('todos'.indexOf(ql)===0){
      items.push({name:'todos',todos:true,initial:'@',color:'room-c2',
        desc:'Para toda la sala'});
    }
    var empiezan=[], contienen=[];
    participantes.forEach(function(pt){
      var n=(pt.name||'').toLowerCase();
      var desc=[pt.conn_name,pt.conn_note,pt.fingerprint].filter(Boolean).join(' · ');
      var item={name:pt.name,client_id:pt.client_id||'',initial:pt.initial||(pt.name||'?').charAt(0).toUpperCase(),
        color:pt.color||'room-c4',desc:desc};
      if(n.indexOf(ql)===0||(pt.fingerprint&&pt.fingerprint.indexOf(ql)===0))empiezan.push(item);
      else if(ql&&n.indexOf(ql)>=0)contienen.push(item);
    });
    return items.concat(empiezan,contienen).slice(0,12);
  }
  function pintarMencion(){
    if(!mentionsEl)return;
    mentionsEl.textContent='';
    mencion.items.forEach(function(item,idx){
      var b=document.createElement('button');
      b.type='button';b.className='room-mention'+(idx===mencion.activa?' activa':'');
      b.id='room-mention-'+idx;
      b.setAttribute('role','option');
      b.setAttribute('aria-selected',idx===mencion.activa?'true':'false');
      var av=document.createElement('span');
      av.className='room-mention-avatar '+item.color;
      av.setAttribute('aria-hidden','true');av.textContent=item.initial;
      var id=document.createElement('span');id.className='room-mention-id';
      var strong=document.createElement('strong');strong.textContent=item.name;
      id.appendChild(strong);
      if(item.desc){
        var small=document.createElement('small');small.textContent=item.desc;
        id.appendChild(small);
      }
      var at=document.createElement('span');at.className='room-mention-at';
      at.textContent='@'+item.name;
      b.appendChild(av);b.appendChild(id);b.appendChild(at);
      /* mousedown (no click) para no perder el foco del textarea. */
      b.addEventListener('mousedown',function(e){e.preventDefault();elegirMencion(item);});
      b.addEventListener('mouseenter',function(){
        if(mencion.activa!==idx){mencion.activa=idx;pintarMencion();}
      });
      mentionsEl.appendChild(b);
    });
    mentionsEl.hidden=false;
    if(text){
      text.setAttribute('aria-expanded','true');
      text.setAttribute('aria-activedescendant','room-mention-'+mencion.activa);
    }
    var activa=mentionsEl.children[mencion.activa];
    if(activa&&activa.scrollIntoView)activa.scrollIntoView({block:'nearest'});
  }
  function actualizarMencion(){
    if(!text||!mentionsEl)return;
    var m=buscarMencion();
    if(!m){mencion.suprimidaDesde=-1;cerrarMencion();return;}
    if(m.desde===mencion.suprimidaDesde){cerrarMencion();return;}
    var items=itemsMencion(m.query);
    if(!items.length){cerrarMencion();return;}
    if(mencion.query!==m.query||mencion.desde!==m.desde)mencion.activa=0;
    mencion.abierta=true;mencion.desde=m.desde;mencion.query=m.query;
    mencion.items=items;
    if(mencion.activa>=items.length)mencion.activa=items.length-1;
    pintarMencion();
  }
  function elegirMencion(item){
    if(!text)return;
    var caret=text.selectionStart;
    var insertado='@'+item.name+' ';
    text.value=text.value.slice(0,mencion.desde)+insertado+text.value.slice(caret);
    var pos=mencion.desde+insertado.length;
    mencion.suprimidaDesde=mencion.desde;
    cerrarMencion();
    if(to)to.value=item.todos?'':(item.client_id||item.name);
    text.focus();
    text.setSelectionRange(pos,pos);
    text.dispatchEvent(new Event('input',{bubbles:true}));
  }
  /* Primera mencion valida del texto: nombre, {todos:true} o null.
     Espejo de mentionRecipient en el servidor. */
  function destinoDesdeTexto(texto){
    var candidatos=participantes.slice()
      .sort(function(a,b){return (b.name||'').length-(a.name||'').length;});
    for(var i=0;i<texto.length;i++){
      if(texto[i]!=='@')continue;
      if(i>0&&/[\p{L}\p{N}_@]/u.test(texto[i-1]))continue;
      var resto=texto.slice(i+1);
      if(/^todos(?![\p{L}\p{N}_])/iu.test(resto))return {todos:true};
      for(var j=0;j<candidatos.length;j++){
        var nombre=candidatos[j].name||'';
        if(resto.slice(0,nombre.length).toLowerCase()!==nombre.toLowerCase())continue;
        var despues=resto.charAt(nombre.length);
        if(!despues||!/[\p{L}\p{N}_]/u.test(despues))return {name:nombre,client_id:candidatos[j].client_id||nombre};
      }
    }
    return null;
  }
  if(text){
    text.addEventListener('input',actualizarMencion);
    text.addEventListener('click',actualizarMencion);
    text.addEventListener('keyup',function(e){
      if(e.key==='ArrowLeft'||e.key==='ArrowRight'||e.key==='Home'||e.key==='End')actualizarMencion();
    });
    text.addEventListener('blur',function(){setTimeout(cerrarMencion,120);});
  }
  document.addEventListener('mousedown',function(e){
    if(mencion.abierta&&composer&&!composer.contains(e.target))cerrarMencion();
  });

  /* Responder: rellena reply_to y destinatario. */
  document.addEventListener('click',function(e){
    var b=e.target.closest?e.target.closest('.room-reply'):null;
    if(b&&replyTo){
      replyTo.value=b.getAttribute('data-reply-to')||'';
      var autor=b.getAttribute('data-reply-author')||'';
      var autorId=b.getAttribute('data-reply-client')||'';
      if(to&&autorId&&autorId!=='user')to.value=autorId;
      chipConQuitar(chip,'Respondiendo a #'+replyTo.value+' ('+autor+')',function(){
        replyTo.value='';chip.hidden=true;
        if(to&&to.value===autorId)to.value='';
      });
      if(text)text.focus();
    }
  });

  /* Adjuntar nota: el modal lista las claves; clic la cita. */
  function ponerRef(clave,resumen){
    if(!ref)return;
    ref.value=clave;
    chipConQuitar(refChip,'Nota adjunta: '+clave+(resumen?' — '+resumen:''),function(){
      ref.value='';refChip.hidden=true;
    });
    var modal=$('modal-room-attach');
    if(modal)modal.classList.remove('open');
    if(text)text.focus();
  }
  document.addEventListener('click',function(e){
    var item=e.target.closest?e.target.closest('.room-attach-item'):null;
    if(item)ponerRef(item.getAttribute('data-key')||'',item.getAttribute('data-summary')||'');
  });
  var buscar=$('room-attach-search');
  if(buscar){
    buscar.addEventListener('input',function(){
      var q=buscar.value.trim().toLowerCase();
      document.querySelectorAll('.room-attach-item').forEach(function(item){
        var texto=((item.getAttribute('data-key')||'')+' '+(item.getAttribute('data-summary')||'')).toLowerCase();
        item.hidden=q!==''&&texto.indexOf(q)<0;
      });
    });
  }
  var quitarRef=$('room-ref-remove');
  if(quitarRef)quitarRef.addEventListener('click',function(){
    ref.value='';refChip.hidden=true;
  });

  /* --- pintar burbujas (espejo de renderBubble, con textContent) --- */
  function lastMsg(){
    var all=chatEl.querySelectorAll('.room-msg:not([data-temp])');
    return all.length?all[all.length-1]:null;
  }
  function emptyState(){
    if(chatEl.querySelector('.room-msg'))return;
    if(chatEl.querySelector('.room-empty'))return;
    var d=document.createElement('div');
    d.className='room-empty';
    d.innerHTML=ICON_ROOMS;
    var st=document.createElement('strong');
    st.textContent=pendingMine?'Sin preguntas para ti':'Sin mensajes todavía';
    var sp=document.createElement('span');
    sp.textContent=pendingMine?'Cuando un agente te pregunte algo, aparecerá aquí.':
      'Escribe el primero o espera a que un agente entre a la sala.';
    d.appendChild(st);d.appendChild(sp);
    chatEl.appendChild(d);
  }
  function capDom(){
    var all=chatEl.querySelectorAll('.room-msg');
    if(all.length<=200){limpiarDias();return;}
    /* Al podar mensajes viejos con el scroll de pagina arriba,
       compensa el desplazamiento para que la vista no salte. */
    var ancla=all[all.length-1];
    var antes=ancla.getBoundingClientRect().top;
    var abajo=nearBottom();
    while(all.length>200){
      all[0].remove();
      all=chatEl.querySelectorAll('.room-msg');
    }
    if(!abajo)window.scrollBy(0,ancla.getBoundingClientRect().top-antes);
    limpiarDias();
  }
  function limpiarDias(){
    /* Separadores de dia huerfanos fuera. */
    chatEl.querySelectorAll('.room-day').forEach(function(d){
      var n=d.nextElementSibling;
      if(!n||n.classList.contains('room-day'))d.remove();
    });
  }
  function buildBubble(msg,temp){
    var prev=lastMsg();
    var agrupado=!!prev&&prev.getAttribute('data-from-user')===String(!!msg.from_user)&&
      (prev.getAttribute('data-author')||'').toLowerCase()===(msg.author||'').toLowerCase()&&
      prev.getAttribute('data-client')===(msg.client_id||'')&&
      prev.getAttribute('data-day')===(msg.day||'');
    var wrap=document.createElement('div');
    wrap.className='room-msg '+(msg.from_user?'room-msg-own':'room-msg-other')+(agrupado?' room-msg-grouped':'');
    if(temp)wrap.setAttribute('data-temp','1');
    if(msg.id)wrap.id='msg-'+msg.id;
    wrap.setAttribute('data-msg-id',msg.id||'');
    wrap.setAttribute('data-seq',msg.seq||'');
    wrap.setAttribute('data-author',msg.author||'');
    wrap.setAttribute('data-client',msg.client_id||'');
    wrap.setAttribute('data-to-client',msg.to_client_id||'');
    wrap.setAttribute('data-from-user',String(!!msg.from_user));
    wrap.setAttribute('data-day',msg.day||'');
    if(!msg.from_user){
      var av=document.createElement('span');
      av.className='room-msg-avatar '+(agrupado?'room-msg-avatar-empty':(msg.color||''));
      av.setAttribute('aria-hidden','true');
      if(!agrupado)av.textContent=msg.initial||'?';
      wrap.appendChild(av);
    }
    var bubble=document.createElement('div');
    bubble.className='room-bubble';
    if(!msg.from_user&&!agrupado){
      var author=document.createElement('div');
      author.className='room-msg-author '+(msg.color||'');
      var strong=document.createElement('strong');
      strong.title=msg.client_id||'';
      strong.textContent=msg.author||'';
      author.appendChild(strong);
      if(msg.author_fingerprint){
        var fp=document.createElement('span');
        fp.className='room-fingerprint';
        fp.title='Huella pública de su conexión: sale de su ID, no se puede copiar cambiando el nombre';
        fp.textContent=msg.author_fingerprint;
        author.appendChild(fp);
      }
      if(msg.conn_name){
        var cn=document.createElement('span');
        cn.className='muted';cn.textContent='('+msg.conn_name+')';
        author.appendChild(document.createTextNode(' '));author.appendChild(cn);
      }
      if(msg.conn_note){
        var nc=document.createElement('span');nc.className='note-chip';
        var ch=document.createElement('span');ch.className='chip';
        ch.textContent=msg.conn_note;nc.appendChild(ch);author.appendChild(nc);
      }
      bubble.appendChild(author);
    }
    if(msg.reply_to){
      var q=document.createElement(msg.quote_text?'a':'div');
      q.className='room-quote';
      if(msg.quote_text){
        q.href='#msg-'+msg.reply_to;
        var qa=document.createElement('strong');qa.textContent=msg.quote_author||'';
        var qt=document.createElement('span');qt.textContent=msg.quote_text;
        q.appendChild(qa);q.appendChild(qt);
      }else{
        var qs=document.createElement('span');
        qs.textContent='Respuesta a #'+msg.reply_to;q.appendChild(qs);
      }
      bubble.appendChild(q);
    }
    if(msg.memory_ref){
      var refA=document.createElement('a');
      refA.className='room-ref';
      refA.href='/modules/rooms/memory?id='+encodeURIComponent(roomId)+'&key='+encodeURIComponent(msg.memory_ref);
      refA.title='Abrir en Memoria';
      refA.innerHTML=ICON_MEMORY;
      var rid=document.createElement('span');rid.className='room-ref-id';
      var code=document.createElement('code');code.textContent=msg.memory_ref;
      var small=document.createElement('small');small.textContent=msg.memory_summary||'';
      rid.appendChild(code);rid.appendChild(small);refA.appendChild(rid);
      bubble.appendChild(refA);
    }
    if(msg.text){
      var tx=document.createElement('div');
      tx.className='room-msg-text';tx.textContent=msg.text;
      bubble.appendChild(tx);
    }
    var meta=document.createElement('div');
    meta.className='room-msg-meta';
    if(msg.to){
      var dest=document.createElement('span');
      dest.textContent='para '+(msg.to.toLowerCase()==='user'?'ti':msg.to);
      meta.appendChild(dest);
    }
    if(msg.question){
      var badge=document.createElement('span');
      badge.className='badge'+(msg.pending?' ok':'');
      badge.setAttribute('data-question-badge','1');
      badge.textContent=msg.pending?'Pregunta pendiente':'Pregunta resuelta';
      meta.appendChild(badge);
    }
    var clock=document.createElement('span');
    clock.textContent=msg.clock||'';
    meta.appendChild(clock);
    if(msg.from_user){
      var ticks=document.createElement('span');
      ticks.className='room-ticks';ticks.innerHTML=ICON_TICKS;
      meta.appendChild(ticks);
    }
    bubble.appendChild(meta);
    wrap.appendChild(bubble);
    if(!temp&&msg.id){
      var actions=document.createElement('span');
      actions.className='room-msg-actions';
      var autor=msg.from_user?'user':(msg.author||'');
      var reply=document.createElement('button');
      reply.className='icon-btn small room-reply';reply.type='button';
      reply.title='Responder';reply.setAttribute('aria-label','Responder a '+autor);
      reply.setAttribute('data-reply-to',msg.id);
      reply.setAttribute('data-reply-author',autor);
      reply.setAttribute('data-reply-client',msg.client_id||'');
      reply.innerHTML=ICON_REPLY;
      var del=document.createElement('button');
      del.className='btn danger';del.type='button';del.title='Borrar';
      del.setAttribute('aria-label','Borrar');
      del.setAttribute('data-confirm-action','/modules/rooms/message/delete?room_id='+roomId+'&message_id='+msg.id);
      del.setAttribute('data-confirm-title','Borrar mensaje');
      del.setAttribute('data-confirm-text','Se borrara el mensaje #'+msg.id+' de '+autor+'. No se puede recuperar.');
      del.setAttribute('data-confirm-label','Borrar');
      del.setAttribute('data-confirm-class','danger');
      del.innerHTML=ICON_TRASH;
      actions.appendChild(reply);actions.appendChild(del);
      wrap.appendChild(actions);
    }
    return {wrap:wrap,agrupado:agrupado};
  }
  function appendMessage(msg,opts){
    opts=opts||{};
    if(msg.id&&document.getElementById('msg-'+msg.id))return false;
    if(pendingMine&&!opts.temp&&!(msg.question&&msg.pending&&(msg.to||'').toLowerCase()==='user'))return false;
    var empty=chatEl.querySelector('.room-empty');
    if(empty)empty.remove();
    var prev=lastMsg();
    var prevDay=prev?prev.getAttribute('data-day'):'';
    if(msg.day&&msg.day!==prevDay){
      var day=document.createElement('div');
      day.className='room-day';
      var ds=document.createElement('span');ds.textContent=msg.day;
      day.appendChild(ds);chatEl.appendChild(day);
    }
    var built=buildBubble(msg,opts.temp);
    chatEl.appendChild(built.wrap);
    capDom();
    return true;
  }
  function removeMessage(id){
    var el=document.getElementById('msg-'+id);
    if(el)el.remove();
    capDom();emptyState();
  }
  function clearDom(){
    chatEl.querySelectorAll('.room-msg,.room-day').forEach(function(el){el.remove();});
    emptyState();
    if(pill)pill.hidden=true;
  }

  /* --- aplicar delta (SSE, sondeo respaldo o respuesta AJAX) --- */
  /* Visto estilo WhatsApp en mensajes propios: dos palomitas al
     enviar, azules cuando el destinatario (o alguien, si era para
     todos) ya lo recibio por room_sync. Se repinta con cada delta
     porque participantes trae last_read_seq de cada uno. */
  function pintarVistos(){
    chatEl.querySelectorAll('.room-msg-own').forEach(function(el){
      var ticks=el.querySelector('.room-ticks');
      if(!ticks)return;
      var seq=parseInt(el.getAttribute('data-seq'),10)||0;
      var toClient=el.getAttribute('data-to-client')||'';
      function etiqueta(p){return p.name+(p.fingerprint?' · '+p.fingerprint:'');}
      var seen=false,title='';
      if(seq<=0){ticks.classList.remove('room-ticks-seen');ticks.title='Enviando…';return;}
      if(toClient&&toClient!=='user'){
        var dest=null;
        participantes.forEach(function(p){if(p.client_id===toClient)dest=p;});
        if(!dest)title='Enviado · el destinatario aún no entra a la sala';
        else if((dest.last_read_seq||0)>=seq){seen=true;title='Visto por '+etiqueta(dest);}
        else title='Enviado · aún no lo ve '+etiqueta(dest);
      }else{
        var vistos=[],faltan=[];
        participantes.forEach(function(p){
          if((p.last_read_seq||0)>=seq)vistos.push(etiqueta(p));
          else faltan.push(etiqueta(p));
        });
        if(!participantes.length)title='Enviado · sin agentes en la sala todavía';
        else if(!vistos.length)title='Enviado · aún no lo ve nadie ('+faltan.join(', ')+')';
        else if(!faltan.length){seen=true;title='Visto por todos: '+vistos.join(', ');}
        else{seen=true;title='Visto por '+vistos.join(', ')+' · falta '+faltan.join(', ');}
      }
      ticks.classList.toggle('room-ticks-seen',seen);
      ticks.title=title;ticks.setAttribute('aria-label',title);
    });
  }
  function updateState(d){
    var state=$('room-state');
    if(state){
      var pausada=!!d.paused;
      state.className='room-state '+(pausada?'room-state-paused':'room-state-on');
      state.title=pausada?'Sala pausada':'Sala activa';
      state.setAttribute('aria-label',state.title);
    }
    var form=$('room-pause-form'), btn=$('room-pause-btn');
    if(form&&btn){
      var pausada2=!!d.paused;
      form.action='/modules/rooms/pause?room_id='+roomId+'&paused='+(pausada2?'0':'1');
      var ico=btn.querySelector('.room-menu-ico'), lab=btn.querySelector('.room-menu-label');
      if(ico)ico.innerHTML=pausada2?ICON_PLAY:ICON_PAUSE;
      if(lab)lab.textContent=pausada2?'Reanudar sala':'Pausar sala';
      btn.title=pausada2?'Reanudar la sala: los agentes podrán publicar':'Pausar la sala: los agentes no podrán publicar';
      btn.setAttribute('aria-label',btn.title);
    }
    var link=$('room-pending-link'), count=$('room-pending-count');
    if(link&&count&&typeof d.pending_for_user==='number'){
      count.textContent=d.pending_for_user;
      link.hidden=d.pending_for_user===0;
    }
    if(d.participants){
      ponerParticipantes(d.participants);
      var nombres=participantes.map(function(p){return p.name;});
      var sub=$('room-subtitle');
      if(sub&&nombres.length){
        var resto='';
        var actual=sub.getAttribute('title')||'';
        var idx=actual.indexOf(' · ');
        if(idx>=0)resto=actual.slice(idx);
        var nuevo=nombres.join(', ')+resto;
        sub.textContent=nuevo;sub.title=nuevo;
      }
      if(mencion.abierta)actualizarMencion();
      pintarVistos();
    }
    if(d.memory_changed&&d.memory_index)rebuildAttach(d.memory_index);
  }
  function rebuildAttach(index){
    var list=$('room-attach-list');
    var modal=$('modal-room-attach');
    if(!modal)return;
    var dialog=modal.querySelector('.dialog');
    if(!dialog)return;
    /* Quita buscador/lista/vacio anteriores, conserva la cabecera. */
    dialog.querySelectorAll('#room-attach-search,.room-attach-list,.room-attach-empty').forEach(function(el){el.remove();});
    if(!index.length){
      var p=document.createElement('p');
      p.className='muted room-attach-empty';
      p.textContent='Sin claves de memoria todavía.';
      dialog.appendChild(p);
      return;
    }
    var search=document.createElement('input');
    search.id='room-attach-search';search.placeholder='Buscar clave o resumen';
    search.autocomplete='off';search.setAttribute('aria-label','Buscar clave');
    search.addEventListener('input',function(){
      var q=search.value.trim().toLowerCase();
      list.querySelectorAll('.room-attach-item').forEach(function(item){
        var texto=((item.getAttribute('data-key')||'')+' '+(item.getAttribute('data-summary')||'')).toLowerCase();
        item.hidden=q!==''&&texto.indexOf(q)<0;
      });
    });
    list=document.createElement('div');
    list.className='room-attach-list';list.id='room-attach-list';
    index.forEach(function(e){
      var item=document.createElement('button');
      item.className='room-attach-item';item.type='button';
      item.setAttribute('data-key',e.key);item.setAttribute('data-summary',e.summary||'');
      item.innerHTML=ICON_MEMORY;
      var id=document.createElement('span');id.className='room-attach-id';
      var code=document.createElement('code');code.textContent=e.key;
      var small=document.createElement('small');small.className='muted';small.textContent=e.summary||'';
      id.appendChild(code);id.appendChild(small);item.appendChild(id);
      var badge=document.createElement('span');badge.className='badge';badge.textContent='v'+e.version;
      item.appendChild(badge);list.appendChild(item);
    });
    dialog.appendChild(search);dialog.appendChild(list);
  }
  function applyDelta(d){
    if(!d)return;
    if(d.reset){location.reload();return;}
    var estabaAbajo=nearBottom();
    var nuevos=0, nuevosAgente=0;
    if(d.cleared)clearDom();
    (d.deleted||[]).forEach(removeMessage);
    (d.messages||[]).forEach(function(msg){
      /* Si el SSE trae mi mensaje antes que la respuesta AJAX,
         quita el optimista equivalente para no duplicar. */
      if(msg.from_user){
        chatEl.querySelectorAll('[data-temp]').forEach(function(t){
          var tx=t.querySelector('.room-msg-text');
          if(tx&&tx.textContent===msg.text)t.remove();
        });
      }
      if(appendMessage(msg)){nuevos++;if(!msg.from_user)nuevosAgente++;}
    });
    (d.resolved||[]).forEach(function(id){
      var el=document.getElementById('msg-'+id);
      if(!el)return;
      if(pendingMine){removeMessage(id);return;}
      var badge=el.querySelector('[data-question-badge]');
      if(badge){badge.className='badge';badge.textContent='Pregunta resuelta';}
    });
    if(typeof d.seq==='number'&&d.seq>seq)seq=d.seq;
    updateState(d);
    if(nuevos){
      if(estabaAbajo)scrollBottom(true);
      else if(pill)pill.hidden=false;
    }
    /* Aviso si no esta mirando: pestana oculta, ventana sin foco
       o scroll arriba leyendo historial. */
    if(nuevosAgente&&!d.cleared){
      var mirando=!document.hidden&&document.hasFocus()&&estabaAbajo;
      if(!mirando){roomSumarNoLeidos(nuevosAgente);roomBeep();}
    }
  }

  /* SSE primario; sondeo de respaldo si no abre en 5s o se cierra. */
  var pollTimer=null, sseOk=false, lastSse=Date.now();
  function startPoll(){
    if(pollTimer)return;
    pollTimer=setInterval(function(){
      if(document.hidden)return;
      fetch('/modules/rooms/state?id='+encodeURIComponent(roomId)+'&after='+seq,
        {credentials:'same-origin',headers:{'Accept':'application/json'}})
        .then(function(r){return r.ok?r.json():null;})
        .then(function(d){if(d)applyDelta(d);})
        .catch(function(){});
    },2000);
  }
  function stopPoll(){
    if(pollTimer){clearInterval(pollTimer);pollTimer=null;}
  }
  if(window.EventSource){
    var source=new EventSource('/modules/rooms/events?id='+encodeURIComponent(roomId)+'&after='+seq);
    source.addEventListener('room',function(e){
      sseOk=true;lastSse=Date.now();stopPoll();
      try{applyDelta(JSON.parse(e.data));}catch(err){}
    });
    source.onerror=function(){
      if(source.readyState===EventSource.CLOSED)startPoll();
    };
    source.addEventListener('ping',function(){
      sseOk=true;lastSse=Date.now();stopPoll();
    });
    setTimeout(function(){if(!sseOk)startPoll();},5000);
    /* Si un proxy bufferiza el SSE tras abrir, el ping deja de
       llegar: sondeo de respaldo hasta que vuelva un evento. */
    setInterval(function(){
      if(sseOk&&Date.now()-lastSse>35000)startPoll();
    },10000);
  }else{
    startPoll();
  }

  /* --- AJAX: enviar, pausar, borrar y vaciar sin recargar --- */
  function ajaxPost(url,formData){
    return fetch(url,{method:'POST',body:formData,credentials:'same-origin',
      headers:{'Accept':'application/json','X-Requested-With':'fetch'}})
      .then(function(r){
        return r.json().catch(function(){return {};}).then(function(d){
          if(!r.ok)throw new Error(d.error||'No se pudo completar la accion.');
          return d;
        });
      });
  }
  if(composer&&text){
    var crecer=function(){
      text.style.height='auto';
      text.style.height=Math.min(text.scrollHeight,132)+'px';
    };
    text.addEventListener('input',crecer);
    text.addEventListener('keydown',function(e){
      if(mencion.abierta&&!e.isComposing){
        if(e.key==='ArrowDown'||e.key==='ArrowUp'){
          e.preventDefault();
          var paso=e.key==='ArrowDown'?1:-1;
          mencion.activa=(mencion.activa+paso+mencion.items.length)%mencion.items.length;
          pintarMencion();
          return;
        }
        if((e.key==='Enter'&&!e.shiftKey)||e.key==='Tab'){
          /* Elegir sugerencia: este Enter/Tab NO envia el mensaje. */
          e.preventDefault();
          if(mencion.items[mencion.activa])elegirMencion(mencion.items[mencion.activa]);
          return;
        }
        if(e.key==='Escape'){
          e.preventDefault();
          mencion.suprimidaDesde=mencion.desde;
          cerrarMencion();
          return;
        }
      }
      if(e.key==='Enter'&&!e.shiftKey&&!e.isComposing){
        e.preventDefault();
        if(text.value.trim()!==''||(ref&&ref.value!==''))composer.requestSubmit();
      }
    });
    var enviando=false;
    composer.addEventListener('submit',function(e){
      e.preventDefault();
      if(enviando)return;
      var texto=text.value.trim();
      if(texto===''&&(!ref||ref.value==='')){text.focus();return;}
      enviando=true;
      var sendBtn=composer.querySelector('.room-send');
      if(sendBtn)sendBtn.disabled=true;
      var datos=new FormData(composer);
      var ahora=new Date();
      var clock=('0'+ahora.getHours()).slice(-2)+':'+('0'+ahora.getMinutes()).slice(-2);
      /* La mencion @ del texto manda; si no hay, el destinatario
         oculto (responder a alguien); si tampoco, para todos. */
      var mencionado=destinoDesdeTexto(texto);
      var destino=mencionado?(mencionado.todos?'':(mencionado.client_id||mencionado.name)):(to?to.value:'');
      var destinoNombre=mencionado&&!mencionado.todos?mencionado.name:destino;
      datos.set('to',destino);
      cerrarMencion();
      var tempMsg={author:'user',client_id:'user',from_user:true,text:texto,
        to:destinoNombre,to_client_id:destino,question:!!destino&&/\?\s*$/.test(texto),pending:!!destino&&/\?\s*$/.test(texto),
        reply_to:parseInt(replyTo&&replyTo.value,10)||0,
        memory_ref:ref?ref.value:'',clock:clock,day:'Hoy'};
      var chipTexto=refChip&&!refChip.hidden?refChip.textContent:'';
      if(tempMsg.memory_ref){
        var sep=chipTexto.indexOf(' — ');
        tempMsg.memory_summary=sep>=0?chipTexto.slice(sep+3).trim():'';
      }
      var estabaAbajo=nearBottom();
      appendMessage(tempMsg,{temp:true});
      if(estabaAbajo)scrollBottom(true);
      var guardado={text:text.value,to:to?to.value:'',
        reply:replyTo?replyTo.value:'',ref:ref?ref.value:''};
      text.value='';crecer();
      if(to)to.value='';
      if(replyTo)replyTo.value='';
      if(chip)chip.hidden=true;
      if(ref)ref.value='';
      if(refChip)refChip.hidden=true;
      ajaxPost(composer.action,datos).then(function(d){
        chatEl.querySelectorAll('[data-temp]').forEach(function(t){t.remove();});
        if(d.delta)applyDelta(d.delta);
        else if(d.message)appendMessage(d.message);
        scrollBottom(true);
      }).catch(function(err){
        chatEl.querySelectorAll('[data-temp]').forEach(function(t){t.remove();});
        text.value=guardado.text;crecer();
        if(to)to.value=guardado.to;
        if(replyTo)replyTo.value=guardado.reply;
        if(guardado.ref)ponerRef(guardado.ref,tempMsg.memory_summary||'');
        showError(err.message);
        text.focus();
      }).then(function(){
        enviando=false;
        if(sendBtn)sendBtn.disabled=false;
      });
    });
  }
  var pauseForm=$('room-pause-form');
  if(pauseForm){
    pauseForm.addEventListener('submit',function(e){
      e.preventDefault();
      ajaxPost(pauseForm.action,new FormData(pauseForm))
        .then(function(d){if(d.delta)applyDelta(d.delta);})
        .catch(function(err){showError(err.message);});
    });
  }
  /* Confirmacion Material de borrar/vaciar: intercepta el submit
     del dialogo generico y lo hace por AJAX. */
  document.addEventListener('submit',function(e){
    var f=e.target;
    if(!f||f.id!=='confirm-form')return;
    var action=f.getAttribute('action')||'';
    if(action.indexOf('/modules/rooms/message/delete')!==0&&
       action.indexOf('/modules/rooms/chat/clear')!==0)return;
    e.preventDefault();
    var dialog=$('confirm-dialog');
    if(dialog)dialog.classList.remove('open');
    ajaxPost(action,new FormData(f)).then(function(d){
      if(d.delta)applyDelta(d.delta);
      if(d.deleted)removeMessage(d.deleted);
      if(d.cleared)clearDom();
    }).catch(function(err){showError(err.message);});
  });

  document.addEventListener('visibilitychange',function(){
    if(!document.hidden&&nearBottom())roomLimpiarNoLeidos();
  });
  window.addEventListener('focus',function(){
    if(nearBottom())roomLimpiarNoLeidos();
  });
  var soundBtn=$('room-sound-btn');
  if(soundBtn){
    var ICON_BELL_OFF='<svg viewBox="0 0 24 24"><path d="M8.7 3A6 6 0 0 1 18 8c0 2.4.5 4.3 1.2 5.7M6.3 6.3C6.1 7 6 7.5 6 8c0 7-3 9-3 9h14"/><path d="M10.3 21a1.94 1.94 0 0 0 3.4 0"/><path d="m2 2 20 20"/></svg>';
    var ICON_BELL_ON=soundBtn.querySelector('.room-menu-ico').innerHTML;
    function pintarSonido(){
      soundBtn.querySelector('.room-menu-ico').innerHTML=roomSonido?ICON_BELL_ON:ICON_BELL_OFF;
      var estado=$('room-sound-state');
      if(estado)estado.textContent=roomSonido?'Activado':'Silenciado';
      soundBtn.title=roomSonido?'Silenciar sonido de mensajes nuevos':'Activar sonido de mensajes nuevos';
      soundBtn.setAttribute('aria-label',soundBtn.title);
      soundBtn.setAttribute('aria-pressed',roomSonido?'true':'false');
    }
    pintarSonido();
    soundBtn.addEventListener('click',function(){
      roomSonido=!roomSonido;
      try{localStorage.setItem('rooms-sound',roomSonido?'1':'0');}catch(e){}
      pintarSonido();
      if(roomSonido)roomBeep();
    });
  }

  scrollBottom(false);
  if(window.requestAnimationFrame)requestAnimationFrame(function(){scrollBottom(false);});
}

/* --- memoria Visualizar/Editar + aviso sin guardar --- */
var tabVer=$('room-tab-ver'), tabEditar=$('room-tab-editar'),
    vista=$('room-memory-view'), editor=$('room-memory-edit');
if(tabVer&&tabEditar&&vista&&editor){
  var summary=$('room-memory-summary'), body=$('room-memory-body');
  var baseSummary=summary.value, baseBody=body.value;
  function hayCambios(){return summary.value!==baseSummary||body.value!==baseBody;}
  window.__roomMemoryDirty=hayCambios;
  function setModo(ver){
    tabVer.classList.toggle('activa',ver);
    tabVer.setAttribute('aria-selected',ver?'true':'false');
    tabEditar.classList.toggle('activa',!ver);
    tabEditar.setAttribute('aria-selected',ver?'false':'true');
    vista.hidden=!ver;
    editor.hidden=ver;
    if(!ver)summary.focus();
  }
  tabVer.addEventListener('click',function(){setModo(true);});
  tabEditar.addEventListener('click',function(){setModo(false);});
  /* Si el servidor devolvio conflicto, abre directo en Editar. */
  if(document.querySelector('.room-conflict'))setModo(false);
  /* Salir con cambios sin guardar pide la confirmacion Material
     generica del panel; confirmar navega, cancelar se queda. */
  var destinoPendiente=null;
  document.addEventListener('click',function(e){
    var a=e.target.closest?e.target.closest('a[href]'):null;
    if(!a||!hayCambios())return;
    if(a.getAttribute('href').indexOf('/modules/rooms')!==0)return;
    var d=$('confirm-dialog');
    if(!d)return;
    e.preventDefault();
    destinoPendiente=a.getAttribute('href');
    $('confirm-title').textContent='Cambios sin guardar';
    $('confirm-text').textContent='Tienes cambios sin guardar en esta clave. Si sales, se pierden.';
    var ok=$('confirm-ok');
    ok.textContent='Salir sin guardar';
    ok.className='btn danger';
    d.classList.add('open');
    $('confirm-cancel').focus();
  });
  document.addEventListener('click',function(e){
    if(!destinoPendiente)return;
    var ok=e.target.closest?e.target.closest('#confirm-ok'):null;
    if(!ok)return;
    e.preventDefault();
    var destino=destinoPendiente;
    destinoPendiente=null;
    $('confirm-dialog').classList.remove('open');
    location.href=destino;
  });
  window.addEventListener('beforeunload',function(e){
    if(hayCambios()){e.preventDefault();e.returnValue='';}
  });
  editor.addEventListener('submit',function(){
    baseSummary=summary.value;baseBody=body.value;
  });
}


/* --- Memoria/Ajustes: sondeo 3s si visible, recarga si hay seq
   nuevo y no estas editando ni con un modal abierto. El chat no
   usa esto: va por SSE/AJAX arriba. --- */
var poll=$('room-poll');
if(poll&&!$('room-chat')){
  var roomId2=poll.getAttribute('data-room-id');
  var seq2=parseInt(poll.getAttribute('data-seq'),10)||0;
  document.addEventListener('visibilitychange',function(){
    if(!document.hidden)roomLimpiarNoLeidos();
  });
  setInterval(function(){
    fetch('/modules/rooms/state?id='+encodeURIComponent(roomId2)+'&after='+seq2,
      {credentials:'same-origin',headers:{'Accept':'application/json'}})
      .then(function(r){return r.ok?r.json():null;})
      .then(function(d){
        if(!d||typeof d.seq!=='number'||d.seq<=seq2)return;
        if(document.hidden){
          /* Sin mirar: no recargar, avisar en titulo y con sonido. */
          var n=(d.messages||[]).filter(function(m){return !m.from_user;}).length;
          seq2=d.seq;
          if(n){roomSumarNoLeidos(n);roomBeep();}
          return;
        }
        if(document.querySelector('.backdrop.open'))return;
        if(window.__roomMemoryDirty&&window.__roomMemoryDirty())return;
        location.reload();
      })
      .catch(function(){});
  },3000);
}
})();
