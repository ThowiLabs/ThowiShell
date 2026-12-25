/* ThowiShell - speedtest.js (experimental).
   Componente reutilizable ThowiSpeedtest.createGauge(root): el
   circulo GO que se transforma en gauge, con fases ping/descarga/
   subida. Dos modos comparten la misma UI:
   - enlace:   navegador <-> este servidor.
   - internet: este servidor <-> Cloudflare (progreso por SSE). */
(function(){
'use strict';
function fmt(v){return v>=100?Math.round(v).toString():v.toFixed(1);}
/* Mbps en vivo conservador: el denominador nunca baja de 1.5 s,
   asi la cifra arranca cerca de 0 y sube hacia el promedio real
   sin el pico inicial de los buffers (bytes ya acumulados
   divididos entre una ventana cortisima). Nunca supera el
   promedio acumulado medido hasta ese momento. */
function liveMbps(bytes,elapsedSec){return bytes*8/Math.max(elapsedSec,1.5)/1e6;}
function medianOf(a){var b=a.slice().sort(function(x,y){return x-y;});return b[Math.floor(b.length/2)];}

function createGauge(root){
var q=function(sel){return root.querySelector(sel);};
var num=q('.st-num'),label=q('.st-label'),unit=q('.st-unit'),
arc=q('.st-arc'),dot=q('.st-dot'),ticks=q('.st-ticks');
/* IDs de degradado unicos por instancia del componente. */
var uid='st'+Math.random().toString(36).slice(2,8);
var grads=root.querySelectorAll('linearGradient');
grads[0].id=uid+'-down';grads[1].id=uid+'-up';
var R=140,CIRC=2*Math.PI*R,NS='http://www.w3.org/2000/svg';
arc.style.strokeDasharray=CIRC;arc.style.strokeDashoffset=CIRC;
function frac(mbps){return Math.max(0,Math.min(1,Math.log10(1+mbps)/Math.log10(2001)));}
/* Sin etiqueta 0: cae en el mismo punto superior que 2000. */
[5,10,25,50,100,250,500,1000,2000].forEach(function(v){
var f=frac(v),a=-Math.PI/2+f*2*Math.PI;
var l=document.createElementNS(NS,'line');
l.setAttribute('x1',150+118*Math.cos(a));l.setAttribute('y1',150+118*Math.sin(a));
l.setAttribute('x2',150+126*Math.cos(a));l.setAttribute('y2',150+126*Math.sin(a));
l.setAttribute('class','st-tick');ticks.appendChild(l);
var t=document.createElementNS(NS,'text');
t.setAttribute('x',150+102*Math.cos(a));t.setAttribute('y',150+102*Math.sin(a)+3);
t.setAttribute('class','st-tick-label');t.textContent=v;ticks.appendChild(t);});
/* Conteo suave creciente: el numero mostrado solo SUBE hacia el
   objetivo (desde 0 en cada fase); si el objetivo baja, se queda
   donde esta en vez de perseguirlo hacia abajo. El arco/punto
   siguen al numero, sin saltos ni overshoot. */
var target=0,shown=0,raf=0,pinging=false;
function paint(){
if(target>shown){shown+=(target-shown)*0.085;
if(target-shown<0.05)shown=target;}
num.textContent=fmt(shown);
if(!pinging){
var f=frac(shown),a=-Math.PI/2+f*2*Math.PI;
arc.style.strokeDashoffset=CIRC*(1-f);
dot.setAttribute('cx',150+R*Math.cos(a));
dot.setAttribute('cy',150+R*Math.sin(a));}
if(shown<target)raf=requestAnimationFrame(paint);else raf=0;}
function setTarget(v){target=v;if(!raf)raf=requestAnimationFrame(paint);}
function phaseEl(id){return q('.st-phase[data-phase="'+id+'"]');}
return {
root:root,
state:function(s){root.setAttribute('data-state',s);},
reset:function(){
['ping','down','up'].forEach(function(id){
phaseEl(id).classList.remove('active','done');
q('.st-val[data-phase="'+id+'"]').textContent='—';});
pinging=false;arc.classList.remove('pinging');
this.zero();},
phase:function(id,st){
var el=phaseEl(id);
el.classList.toggle('active',st==='active');
el.classList.toggle('up',id==='up');
el.classList.toggle('done',st==='done');},
setVal:function(id,txt){q('.st-val[data-phase="'+id+'"]').textContent=txt;},
center:function(txt,un,up){
label.textContent=txt;unit.textContent=un;
label.classList.toggle('up',!!up);
arc.style.stroke='url(#'+uid+(up?'-up':'-down')+')';
dot.classList.toggle('up',!!up);},
pinging:function(on){
pinging=on;arc.classList.toggle('pinging',on);
if(on)arc.style.stroke='url(#'+uid+'-down)';},
target:setTarget,
zero:function(){shown=0;target=0;num.textContent='0';arc.style.strokeDashoffset=CIRC;}
};
}
window.ThowiSpeedtest={createGauge:createGauge};

/* --- Ventana del Dashboard: un gauge, dos modos. --- */
var root=document.getElementById('speedtest');
if(!root)return;
var csrf=root.getAttribute('data-csrf');
var appName=root.getAttribute('data-app-name')||'ThowiShell';
var gauge=createGauge(root);
var go=root.querySelector('.st-go'),center=root.querySelector('.st-center'),
stage=root.querySelector('.st-stage'),
againBtn=root.querySelector('.st-again'),errEl=root.querySelector('.st-error'),
note=root.querySelector('.st-note');
var meta={
leftLabel:root.querySelector('.st-meta-left-label'),
leftVal:root.querySelector('.st-meta-left-val'),
rightLabel:root.querySelector('.st-meta-right-label'),
rightVal:root.querySelector('.st-meta-right-val')};
var clientIP=meta.leftVal.textContent,host=meta.rightVal.textContent;
var mode='enlace',running=false,ctrl=null,xhr=null,cancelled=false;
function headers(){return {'X-CSRF-TOKEN':csrf};}
function sleep(ms){return new Promise(function(r){setTimeout(r,ms);});}
function setMode(m){
if(running)return;
mode=m;
root.querySelectorAll('.st-mode').forEach(function(b){
b.classList.toggle('active',b.getAttribute('data-mode')===m);});
errEl.textContent='';
if(m==='internet'){
meta.leftLabel.textContent='Instancia';meta.leftVal.textContent=appName;
meta.rightLabel.textContent='Servidor';meta.rightVal.textContent='Cloudflare';
note.textContent='Mide la salida a internet de la instancia donde corre '+appName+', contra Cloudflare.';
}else{
meta.leftLabel.textContent='Tu conexion';meta.leftVal.textContent=clientIP;
meta.rightLabel.textContent='Servidor';meta.rightVal.textContent=host;
note.textContent='Mide el enlace entre tu navegador y este servidor (LAN o tunel), no tu conexion a internet.';
}}
root.querySelectorAll('.st-mode').forEach(function(b){
b.addEventListener('click',function(){setMode(b.getAttribute('data-mode'));});});

/* Modo enlace: navegador <-> servidor. */
async function linkPing(){
gauge.phase('ping','active');gauge.center('Ping','ms');gauge.pinging(true);gauge.zero();
var samples=[];
for(var i=0;i<9;i++){
if(cancelled)throw 'cancelado';
var t0=performance.now();
var r=await fetch('/speedtest/ping',{method:'POST',headers:headers(),signal:ctrl.signal,cache:'no-store'});
await r.text();
var ms=performance.now()-t0;
samples.push(ms);
/* La primera muestra calienta la conexion (DNS/TLS/tunel) y
   sale altisima: no se muestra. Despues manda la mediana
   corrida, que sube suave desde 0. */
if(samples.length>1){var m=medianOf(samples.slice(1));
gauge.target(m);gauge.setVal('ping',m.toFixed(0));}
await sleep(70);}
var med=medianOf(samples.slice(1));
gauge.setVal('ping',med.toFixed(0));gauge.target(med);
gauge.pinging(false);gauge.phase('ping','done');}
async function linkDownload(){
gauge.phase('down','active');gauge.center('Descarga','Mbps');gauge.zero();
var t0=performance.now();
var r=await fetch('/speedtest/download?seg=7&mb=256',{method:'POST',headers:headers(),signal:ctrl.signal,cache:'no-store'});
if(!r.ok)throw new Error('El servidor respondio '+r.status+' en descarga.');
var reader=r.body.getReader(),bytes=0,mbps=0,el=0;
while(true){
var res=await reader.read();
if(res.done)break;
bytes+=res.value.length;
el=(performance.now()-t0)/1000;
if(el>0.15){mbps=liveMbps(bytes,el);gauge.target(mbps);gauge.setVal('down',fmt(mbps));}
if(el>=5){try{await reader.cancel();}catch(e){}break;}}
el=(performance.now()-t0)/1000;
if(el>0)mbps=bytes*8/el/1e6;
gauge.phase('down','done');gauge.setVal('down',fmt(mbps));}
function linkUpload(){
return new Promise(function(resolve,reject){
gauge.phase('up','active');gauge.center('Subida','Mbps',true);gauge.zero();
var chunk=new Uint8Array(1024*1024);
for(var i=0;i<chunk.length;i++)chunk[i]=(Math.random()*256)|0;
var parts=[];for(var k=0;k<200;k++)parts.push(chunk);
var blob=new Blob(parts,{type:'application/octet-stream'});
xhr=new XMLHttpRequest();
var t0=performance.now(),loaded=0,done=false;
function avg(){var el=(performance.now()-t0)/1000;return el>0?loaded*8/el/1e6:0;}
function finish(){if(!done){done=true;gauge.phase('up','done');gauge.setVal('up',fmt(avg()));resolve(avg());}}
xhr.open('POST','/speedtest/upload?seg=7&mb=200');
xhr.setRequestHeader('X-CSRF-TOKEN',csrf);
xhr.upload.onprogress=function(e){
loaded=e.loaded;
var el=(performance.now()-t0)/1000;
if(el>0.15){var mbps=liveMbps(loaded,el);gauge.target(mbps);gauge.setVal('up',fmt(mbps));}
if(el>=5){xhr.abort();finish();}};
xhr.onload=function(){finish();};
xhr.onerror=function(){if(cancelled)reject('cancelado');else finish();};
xhr.onabort=function(){if(cancelled)reject('cancelado');else finish();};
xhr.send(blob);});}
async function runLink(){
await linkPing();if(cancelled)throw 'cancelado';
await linkDownload();if(cancelled)throw 'cancelado';
await linkUpload();}

/* Modo internet: el servidor mide contra Cloudflare y manda el
   progreso por SSE (POST con CSRF, se lee como stream). */
async function runInternet(){
var r=await fetch('/speedtest/internet',{method:'POST',headers:headers(),signal:ctrl.signal,cache:'no-store'});
if(!r.ok)throw new Error('El servidor respondio '+r.status+'.');
var reader=r.body.getReader(),dec=new TextDecoder(),buf='',finished=false,curPhase='';
function handle(ev){
if(ev.phase!==curPhase&&(ev.phase==='ping'||ev.phase==='down'||ev.phase==='up')){
curPhase=ev.phase;gauge.zero();}
if(ev.phase==='ping'){
gauge.phase('ping','active');gauge.center('Ping','ms');gauge.pinging(true);
gauge.target(ev.ms||0);gauge.setVal('ping',(ev.ms||0).toFixed(0));
if(ev.server)meta.rightVal.textContent=ev.server;
}else if(ev.phase==='down'||ev.phase==='up'){
var up=ev.phase==='up';
gauge.pinging(false);
gauge.phase(ev.phase,'active');
gauge.center(up?'Subida':'Descarga','Mbps',up);
gauge.target(ev.mbps||0);gauge.setVal(ev.phase,fmt(ev.mbps||0));
if(ev.server)meta.rightVal.textContent=ev.server;
}else if(ev.phase==='done'){
finished=true;
gauge.pinging(false);
gauge.setVal('ping',(ev.ping||0).toFixed(0));
gauge.setVal('down',fmt(ev.down||0));gauge.setVal('up',fmt(ev.up||0));
['ping','down','up'].forEach(function(id){gauge.phase(id,'done');});
if(ev.server)meta.rightVal.textContent=ev.server;
}else if(ev.phase==='error'){
throw new Error(ev.error||'Fallo la prueba a internet.');
}}
while(true){
var res=await reader.read();
if(res.done)break;
buf+=dec.decode(res.value,{stream:true});
var lines=buf.split('\n');buf=lines.pop();
for(var i=0;i<lines.length;i++){
var line=lines[i].trim();
if(line.indexOf('data:')===0)handle(JSON.parse(line.slice(5)));}}
if(!finished&&!cancelled)throw new Error('La prueba a internet se corto antes de terminar.');}

function setState(st){
var before=stage.getBoundingClientRect();
gauge.state(st);
var dy=before.top-stage.getBoundingClientRect().top;
if(!dy||!stage.animate)return;
stage.animate([{transform:'translateY('+dy+'px)'},{transform:'translateY(0)'}],
{duration:650,easing:'cubic-bezier(.22,1,.36,1)'});}
async function run(){
if(running)return;
running=true;cancelled=false;ctrl=new AbortController();
errEl.textContent='';gauge.reset();setState('running');
try{
if(mode==='internet')await runInternet();else await runLink();
setState('done');
}catch(e){
gauge.pinging(false);setState('idle');
gauge.zero();
if(!cancelled)errEl.textContent=(e&&e.message)?e.message:'Fallo la prueba.';
}
running=false;xhr=null;}
function cancel(){
if(!running)return;
cancelled=true;
if(ctrl)ctrl.abort();
if(xhr)xhr.abort();}
go.addEventListener('click',run);
againBtn.addEventListener('click',run);
center.addEventListener('click',cancel);
var modal=document.getElementById('speedtest-modal');
modal.addEventListener('click',function(e){
if(e.target===modal||e.target.closest('[data-close-modal]'))cancel();});
document.addEventListener('keydown',function(e){
if(e.key==='Escape'&&modal.classList.contains('open'))cancel();});
})();
