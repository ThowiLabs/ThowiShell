/* ThowiShell · dashboard.js: metricas en vivo y tarjetas de totales. */
(function(){
function gb(n){return (n/1e9).toFixed(1)+' GB'}
function pct(u,t){return t>0?u/t*100:0}
function draw(id,vals){var c=document.getElementById(id);if(!c)return;var x=c.getContext('2d');
var W=c.width,H=c.height;x.clearRect(0,0,W,H);
var cs=getComputedStyle(document.documentElement);
x.strokeStyle=cs.getPropertyValue('--outline-variant');x.lineWidth=1;
[0.25,0.5,0.75].forEach(function(f){x.beginPath();x.moveTo(0,H*f);x.lineTo(W,H*f);x.stroke();});
if(vals.length<2)return;var step=W/59;
x.beginPath();vals.forEach(function(v,i){var px=W-(vals.length-1-i)*step,py=H-4-(Math.max(0,Math.min(100,v))/100)*(H-10);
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
function tick(){fetch('/dashboard.json').then(function(r){return r.json()}).then(function(d){
totales(d.totales);
var ms=d.muestras;if(!ms||!ms.length)return;var last=ms[ms.length-1];
document.getElementById('m-cpu').textContent=last.cpu_pct.toFixed(1)+'%';
document.getElementById('d-cpu').textContent=d.cpu_nucleos+' nucleos'+(last.carga1?' · carga '+last.carga1.toFixed(2):'');
draw('g-cpu',ms.map(function(m){return m.cpu_pct}));
document.getElementById('m-ram').textContent=pct(last.ram_usada,last.ram_total).toFixed(1)+'%';
document.getElementById('d-ram').textContent=gb(last.ram_usada)+' de '+gb(last.ram_total);
draw('g-ram',ms.map(function(m){return pct(m.ram_usada,m.ram_total)}));
document.getElementById('m-disco').textContent=pct(last.disco_usado,last.disco_total).toFixed(1)+'%';
document.getElementById('d-disco').textContent=gb(last.disco_usado)+' de '+gb(last.disco_total);
draw('g-disco',ms.map(function(m){return pct(m.disco_usado,m.disco_total)}));
document.getElementById('m-uptime').textContent=uptime(last.uptime_seg);
if(last.gpu){document.getElementById('card-gpu').hidden=false;
document.getElementById('m-gpu-name').textContent=last.gpu.nombre;
document.getElementById('m-gpu').textContent=last.gpu.uso_pct.toFixed(0)+'%';
document.getElementById('d-gpu').textContent='VRAM '+(last.gpu.vram_usada_mb/1024).toFixed(1)+' de '+(last.gpu.vram_total_mb/1024).toFixed(1)+' GB';
draw('g-gpu',ms.map(function(m){return m.gpu?m.gpu.uso_pct:0}));}
}).catch(function(){});}
tick();setInterval(tick,2000);
})();
