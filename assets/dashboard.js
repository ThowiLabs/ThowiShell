/* ThowiShell · dashboard.js: metricas en vivo y tarjetas de totales. */
(function(){
function gb(n){return (n/1e9).toFixed(1)+' GB'}
function pct(u,t){return t>0?u/t*100:0}
function rate(bps){if(bps>=1e9)return (bps/1e9).toFixed(2)+' GB/s';
if(bps>=1e6)return (bps/1e6).toFixed(1)+' MB/s';
if(bps>=1e3)return (bps/1e3).toFixed(1)+' KB/s';
return Math.round(bps)+' B/s'}
function cores(n){return (Math.round(n*100)/100).toString().replace('.',',')}
function draw(id,vals,max){var c=document.getElementById(id);if(!c)return;var x=c.getContext('2d');
var W=c.width,H=c.height;x.clearRect(0,0,W,H);
var cs=getComputedStyle(document.documentElement);
x.strokeStyle=cs.getPropertyValue('--outline-variant');x.lineWidth=1;
[0.25,0.5,0.75].forEach(function(f){x.beginPath();x.moveTo(0,H*f);x.lineTo(W,H*f);x.stroke();});
if(vals.length<2)return;var step=W/59;var top=max||100;
x.beginPath();vals.forEach(function(v,i){var px=W-(vals.length-1-i)*step,py=H-4-(Math.max(0,Math.min(top,v))/top)*(H-10);
if(i===0)x.moveTo(px,py);else x.lineTo(px,py);});
x.strokeStyle=cs.getPropertyValue('--primary');x.lineWidth=2.4;x.lineJoin='round';x.stroke();
x.lineTo(W,H);x.lineTo(W-(vals.length-1)*step,H);x.closePath();
x.fillStyle=cs.getPropertyValue('--primary-container');x.globalAlpha=.55;x.fill();x.globalAlpha=1;}
function uptime(s){var d=Math.floor(s/86400),h=Math.floor(s%86400/3600),m=Math.floor(s%3600/60);
return 'Activo '+(d>0?d+'d ':'')+h+'h '+m+'m';}
function totales(t){if(!t)return;
function set(id,v,sub){document.getElementById('t-'+id).textContent=v;document.getElementById('s-'+id).textContent=sub;}
set('tokens',t.tokens,t.tokens_activos+' usados en la ultima hora');
set('tuneles',t.tuneles,t.tuneles_activos+' activos');
set('procesos',t.procesos_corriendo,t.procesos+' en total');
set('clientes',t.clientes,'en la ultima hora · '+t.clientes_autorizados+' autorizados');}
/* Una tarjeta por GPU, creada al vuelo segun las que haya. */
var gpuCards={};
function gpuCard(g){var id='gpu'+g.indice;
if(!gpuCards[id]){var d=document.createElement('div');d.className='card metric';d.id='card-'+id;
d.innerHTML='<div class="metric-head"><span id="m-'+id+'-name">GPU</span>'+
'<strong id="m-'+id+'">—</strong></div>'+
'<canvas id="g-'+id+'" width="520" height="110" aria-label="Historial de GPU"></canvas>'+
'<div class="muted" id="d-'+id+'"></div>';
document.getElementById('gpu-cards').appendChild(d);gpuCards[id]=d;}
return id;}
function guardian(alerts){var el=document.getElementById('guardian-alert');if(!el)return;
if(!alerts||!alerts.length){el.hidden=true;el.innerHTML='';return;}
var crit=alerts.some(function(a){return a.nivel==='critico'});
el.className='guardian-alert'+(crit?' critico':'');el.hidden=false;
var msgs=alerts.map(function(a){var s=document.createElement('span');s.textContent=a.mensaje;return s.innerHTML;});
el.innerHTML='<svg viewBox="0 0 24 24"><path d="M12 3 2.5 20h19z"/><path d="M12 10v4M12 17.5v.5"/></svg><div><strong>Guardián</strong><span>'+msgs.join('<br>')+'</span></div>';}
function tick(){fetch('/dashboard.json').then(function(r){return r.json()}).then(function(d){
totales(d.totales);guardian(d.guardian);
var ms=d.muestras;if(!ms||!ms.length)return;var last=ms[ms.length-1];
document.getElementById('m-cpu').textContent=last.cpu_pct.toFixed(1)+'%';
document.getElementById('d-cpu').textContent=cores(d.cpu_nucleos)+' nucleos'+
(d.cpu_nucleos_host&&d.cpu_nucleos<d.cpu_nucleos_host?' de '+d.cpu_nucleos_host+' del host':'')+
(last.carga1?' · carga '+last.carga1.toFixed(2):'');
draw('g-cpu',ms.map(function(m){return m.cpu_pct}));
document.getElementById('m-ram').textContent=pct(last.ram_usada,last.ram_total).toFixed(1)+'%';
document.getElementById('d-ram').textContent=gb(last.ram_usada)+' de '+gb(last.ram_total);
draw('g-ram',ms.map(function(m){return pct(m.ram_usada,m.ram_total)}));
document.getElementById('m-disco').textContent=pct(last.disco_usado,last.disco_total).toFixed(1)+'%';
document.getElementById('d-disco').textContent=gb(last.disco_usado)+' de '+gb(last.disco_total);
draw('g-disco',ms.map(function(m){return pct(m.disco_usado,m.disco_total)}));
document.getElementById('m-red').textContent='↓ '+rate(last.red_bajada_bps)+' · ↑ '+rate(last.red_subida_bps);
document.getElementById('d-red').textContent='total ↓ '+gb(last.red_bajada_total)+' · ↑ '+gb(last.red_subida_total);
var netVals=ms.map(function(m){return m.red_bajada_bps+m.red_subida_bps});
draw('g-red',netVals,Math.max.apply(null,netVals.concat([1])));
document.getElementById('m-uptime').textContent=uptime(last.uptime_seg);
var seen={};
(last.gpus||[]).forEach(function(g){var id=gpuCard(g);seen[id]=true;
document.getElementById('m-'+id+'-name').textContent='GPU '+g.indice+' · '+g.nombre;
document.getElementById('m-'+id).textContent=g.uso_pct.toFixed(0)+'%';
document.getElementById('d-'+id).textContent='VRAM '+(g.vram_usada_mb/1024).toFixed(1)+' de '+(g.vram_total_mb/1024).toFixed(1)+' GB';
draw('g-'+id,ms.map(function(m){var f=(m.gpus||[]).filter(function(x){return x.indice===g.indice})[0];
return f?f.uso_pct:0}));});
Object.keys(gpuCards).forEach(function(id){if(!seen[id]){gpuCards[id].remove();delete gpuCards[id];}});
}).catch(function(){});}
tick();setInterval(tick,2000);
})();
