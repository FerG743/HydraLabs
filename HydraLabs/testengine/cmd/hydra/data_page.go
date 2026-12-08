package main

// dataPageHTML: the Data tab. Pages on the left (with how many of their fields have data); the picked page's fields
// (.env name, value, locator) and its buttons and tabs (locator), and the page picture with the picked element boxed.
const dataPageHTML = `<!doctype html><html lang=en><head><meta charset=utf-8><title>Data · {{APP}}</title>
<meta name=viewport content="width=device-width,initial-scale=1">
<style>
body{font:14px system-ui;margin:0;color:#222;background:#fff;display:flex;height:100vh}
aside{width:230px;border-right:1px solid #ddd;overflow:auto;padding:10px}
aside button{display:flex;justify-content:space-between;width:100%;text-align:left;font:14px system-ui;padding:6px 8px;margin:2px 0;border:1px solid transparent;border-radius:6px;background:none;cursor:pointer}
aside button[aria-current=true]{border-color:#888;background:#f2f2f2}
main{flex:1;display:flex;min-width:0}
#list{flex:1;overflow:auto;padding:10px 14px;min-width:0}
#pic{width:42%;overflow:auto;border-left:1px solid #ddd;position:relative}
#pic .wrap{position:relative}#pic img{width:100%;display:block}
.hl{position:absolute;border:3px solid #e33;background:#e3333322;border-radius:4px;box-shadow:0 0 0 4000px #0004;pointer-events:none}
.row{border:1px solid #ddd;border-radius:8px;padding:8px 10px;margin:6px 0;cursor:pointer}.row.on{border-color:#e33}
.row input{font:13px ui-monospace,monospace;padding:3px 6px;margin:2px 0}.row .loc{width:100%;box-sizing:border-box}
.row .env{width:200px}.row .val{width:220px}
small{color:#666}.ok{color:#18794e}.bad{color:#b42318}.tag{font-size:12px;border:1px solid #ccc;border-radius:10px;padding:0 6px;margin-left:4px}
h2{font-size:16px;margin:4px 0}h3{font-size:14px;margin:14px 0 4px}#msg{font-weight:600;min-height:1.2em}
@media (prefers-color-scheme: dark){body{color:#eee;background:#16181d}aside button[aria-current=true]{background:#262a33}.row,aside,#pic{border-color:#444}input,textarea,button{background:#1f2229;color:#eee;border:1px solid #555}small{color:#aaa}}
</style></head><body>
<aside aria-label=Pages><b>Pages</b><div><small>fields with data / fields</small></div><nav id=pages></nav></aside>
<main><div id=list><p id=msg role=status></p><div id=body><p><small>Loading…</small></p></div></div><div id=pic aria-label="Page picture"></div></main>
<script>
const $=id=>document.getElementById(id);
const esc=s=>String(s??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
let pages=[], cur=null;
async function post(path,body){const r=await fetch(path,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)});const j=await r.json();if(!r.ok)throw new Error(j.error||'failed');return j}
async function load(){
  const r=await fetch('api/data'); const j=await r.json();
  if(!r.ok){$('body').innerHTML='<p class=bad>'+esc(j.error)+'</p>';return}
  pages=j; const want=decodeURIComponent(location.hash.slice(1));
  showPages(); pick((pages.find(p=>p.page===want)||pages.find(p=>p.page===(cur&&cur.page))||pages.find(p=>p.inputs)||pages[0]).page);
}
function showPages(){
  $('pages').innerHTML=pages.map(p=>'<button data-p="'+esc(p.page)+'"'+(cur&&cur.page===p.page?' aria-current=true':'')+'><span>'+esc(p.page)+'</span><small class='+(p.inputs&&p.ready===p.inputs?'ok':p.inputs?'bad':'')+'>'+(p.inputs?p.ready+' / '+p.inputs:'—')+'</small></button>').join('');
  $('pages').querySelectorAll('button').forEach(b=>b.onclick=()=>pick(b.dataset.p));
}
function pick(page){
  cur=pages.find(p=>p.page===page); history.replaceState(null,'','#'+page); showPages();
  const fields=cur.elements.filter(e=>e.envName), controls=cur.elements.filter(e=>!e.envName);
  $('body').innerHTML='<h2>'+esc(page)+'</h2><p><small>'+(cur.inputs?(cur.ready===cur.inputs?'<span class=ok>every field has data: ready to draft cases</span>':cur.ready+' of '+cur.inputs+' fields have data in .env. Set the rest to draft cases that fill them.'):'no fields on this page')+'</small></p>'+
    (fields.length?'<h3>Fields</h3><small>the .env name a case types from, its value, and the locator the tests use</small>'+fields.map(row).join(''):'')+
    (controls.length?'<h3>Buttons and tabs</h3>'+controls.map(row).join(''):'');
  $('body').querySelectorAll('.row').forEach((el,i)=>el.onclick=e=>{if(e.target.closest('input,button,textarea'))return;show(el)});
  $('pic').innerHTML=cur.shot?'<div class=wrap><img alt="'+esc(page)+'" src="shots/'+encodeURIComponent(cur.shot)+'"><span class=hl hidden></span></div>':'<p><small>No picture: re-crawl the app to get one.</small></p>';
}
function row(e,i){
  const k=cur.elements.indexOf(e), changed=e.locator!==e.crawled;
  const opts=e.options&&e.options.length?'<datalist id=o'+k+'>'+e.options.map(o=>'<option value="'+esc(o)+'">').join('')+'</datalist>':'';
  const data=e.envName?'<div><input class=env id=n'+k+' value="'+esc(e.envName)+'" aria-label=".env name of '+esc(e.name)+'" onchange="envName('+k+')"> = <input class=val id=v'+k+' value="'+esc(e.env.value||'')+'" list=o'+k+' placeholder="'+(e.env.secret?'set (hidden): type to replace':e.env.set?'':'not in .env yet')+'" aria-label="value of '+esc(e.name)+'"> <button onclick="saveVal('+k+')">'+(e.env.set?'Change':'Save to .env')+'</button>'+opts+
    (e.role==='combobox'?'<details><summary><small>'+(e.options&&e.options.length?'options: '+e.options.map(esc).join(', '):'<span class=bad>no options known: type them</span>')+'</small></summary><textarea id=t'+k+' rows=4 placeholder="one option per line">'+esc((e.options||[]).join('\n'))+'</textarea><div><button onclick="saveOpts('+k+')">Save options</button></div></details>':'')+'</div>':'';
  return '<div class=row data-k='+k+'><b>'+esc(e.name)+'</b><span class=tag>'+esc(e.role)+'</span>'+(e.count>1?'<span class=tag>×'+e.count+'</span>':'')+(e.stable?'':'<span class="tag bad">weak locator</span>')+
    (e.under?' <small>shows after '+esc(e.under)+'</small>':'')+(e.incomplete?' <small class=bad>⚠ '+esc(e.incomplete)+'</small>':'')+data+
    '<div><input class=loc id=l'+k+' value="'+esc(e.locator)+'" aria-label="locator of '+esc(e.name)+'"> <button onclick="saveLoc('+k+')">Save locator</button>'+(changed?' <button onclick="resetLoc('+k+')" title="'+esc(e.crawled)+'">Use the crawl\'s</button> <small>changed by a person</small>':'')+'</div></div>';
}
function show(el){
  document.querySelectorAll('.row.on').forEach(x=>x.classList.remove('on')); el.classList.add('on');
  const e=cur.elements[+el.dataset.k], im=$('pic').querySelector('img'), hl=$('pic').querySelector('.hl');
  if(!im)return;
  if(!e.rect){hl.hidden=true;$('msg').textContent=e.name+(e.under?' is not on the picture: it shows after '+e.under:' is not on the picture');return}
  const put=()=>{const W=im.naturalWidth,H=im.naturalHeight;hl.hidden=false;
    Object.assign(hl.style,{left:e.rect.X/W*100+'%',top:e.rect.Y/H*100+'%',width:e.rect.W/W*100+'%',height:e.rect.H/H*100+'%'});
    $('pic').scrollTop=Math.max(0,e.rect.Y/H*im.clientHeight-$('pic').clientHeight/2)};
  im.complete?put():im.onload=put; $('msg').textContent='';
}
async function envName(k){ // another name: show its value, if .env has it
  const n=$('n'+k).value.trim(); const v=(await (await fetch('../design/api/envvalues?names='+encodeURIComponent(n))).json())[n]||{};
  const e=cur.elements[k]; e.envName=n; e.env=v; $('v'+k).value=v.value||''; $('v'+k).nextElementSibling.textContent=v.set?'Change':'Save to .env';
}
async function saveVal(k){
  const e=cur.elements[k], name=$('n'+k).value.trim(), value=$('v'+k).value.trim();
  if(!value){$('msg').textContent='type a value for '+name+' first';return}
  if(e.env.set&&value===e.env.value){$('msg').textContent=name+' already is '+value;return}
  if(!confirm(e.env.set?'Change '+name+(e.env.value?' from '+e.env.value:'')+' to '+value+' in the project .env?':'Save '+name+' = '+value+' to the project .env?'))return;
  try{await post('../design/api/env',{name:name,value:value,change:!!e.env.set});$('msg').textContent=(e.env.set?'changed ':'saved ')+name+' in .env';load()}catch(err){$('msg').textContent=err.message}
}
async function saveOpts(k){ // for a dropdown the crawl could not open
  const e=cur.elements[k];
  try{await post('../design/api/options',{name:e.name,options:$('t'+k).value.split('\n')});$('msg').textContent='saved the options of '+e.name;load()}catch(err){$('msg').textContent=err.message}
}
async function saveLoc(k){
  const e=cur.elements[k], l=$('l'+k).value.trim();
  if(!l||l===e.locator){$('msg').textContent=l?'the locator did not change':'type a locator first';return}
  try{await post('api/locator',{page:cur.page,role:e.role,name:e.name,locator:l});$('msg').textContent='saved the locator of '+e.name+': the next automate uses it';load()}catch(err){$('msg').textContent=err.message}
}
async function resetLoc(k){
  const e=cur.elements[k];
  try{await post('api/locator',{page:cur.page,role:e.role,name:e.name,locator:''});$('msg').textContent=e.name+' uses the crawl\'s locator again';load()}catch(err){$('msg').textContent=err.message}
}
window.onhashchange=()=>{const p=decodeURIComponent(location.hash.slice(1));if(pages.some(x=>x.page===p)&&(!cur||cur.page!==p))pick(p)};
load();
</script></body></html>`
