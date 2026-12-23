/* ThowiShell · processes.js */
(function(){
var timer=null,offset=null,id=null;
function poll(){if(id===null)return;var url='/processes/'+id+'/logs'+(offset===null?'':'?offset='+offset);
fetch(url).then(function(r){return r.json()}).then(function(d){var pre=document.getElementById('proc-logs');
if(offset===null)pre.textContent='';if(d.truncado&&offset!==null)pre.textContent+='\n[salida omitida]\n';
pre.textContent+=d.salida;offset=d.hasta;pre.scrollTop=pre.scrollHeight;
if(d.estado==='corriendo'){timer=setTimeout(poll,1500)}}).catch(function(){timer=setTimeout(poll,3000)});}
document.addEventListener('click',function(e){
var b=e.target.closest?e.target.closest('[data-proc-logs]'):null;
if(b){id=b.getAttribute('data-proc-logs');offset=null;document.getElementById('proc-logs').textContent='';
document.getElementById('modal-logs').classList.add('open');poll();return;}
if(e.target.closest&&e.target.closest('[data-close-modal]')){id=null;if(timer)clearTimeout(timer);}});
})();
