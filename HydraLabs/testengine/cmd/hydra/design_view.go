package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
)

// designView is the drafting page and its API, mounted under the board (/design/). Drafting runs the same code as
// hydra design; saving writes only the passing drafts of a run, and only when someone clicks Save.
func (c Config) designView() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, strings.NewReplacer("{{APP}}", c.App).Replace(designPage))
	})
	mux.HandleFunc("/api/draft", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		reply := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
		if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(405, map[string]string{"error": "POST JSON only"})
			return
		}
		var in struct {
			Requirement string `json:"requirement"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		if strings.TrimSpace(in.Requirement) == "" {
			reply(400, map[string]string{"error": "write the requirement first"})
			return
		}
		d, err := c.Design(in.Requirement, "board", 3)
		if err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		reply(200, d)
	})
	mux.HandleFunc("/api/save", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		reply := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
		if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(405, map[string]string{"error": "POST JSON only"})
			return
		}
		var in struct {
			Run string `json:"run"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		// only a run in this project's design folder; the base name keeps the path inside it
		run := filepath.Join(c.Out, "design", filepath.Base(in.Run))
		d, err := c.LoadDesign(run)
		if err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		keys, err := c.saveDrafts(&d)
		if err == nil {
			err = writeJSON(filepath.Join(run, "design.json"), d)
		}
		if err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		runs := []Run{} // each saved case is automated right away, the same run the terminal gives it
		for _, k := range keys {
			runs = append(runs, c.automateSaved(k))
		}
		reply(200, map[string]any{"keys": keys, "runs": runs})
	})
	mux.HandleFunc("/api/inputs", func(w http.ResponseWriter, r *http.Request) { // the pages and every input the crawl knows
		w.Header().Set("Content-Type", "application/json")
		cr, err := c.loadCrawl()
		if err != nil || cr == nil {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]string{"error": "no crawl yet: run hydra crawl first"})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"pages": crawlPaths(cr), "inputs": inputsOfHand(cr, readEnvKeys(filepath.Join(c.Home, ".env")), loadHandOptions(c.handOptionsPath())), "sweeps": sweepsFromFile(c.crawlPath()), "locators": pageLocators(cr), "spines": c.loadSpines()})
	})
	mux.HandleFunc("/api/options", func(w http.ResponseWriter, r *http.Request) { // a person's options for a dropdown the crawl could not open
		w.Header().Set("Content-Type", "application/json")
		reply := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
		if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(405, map[string]string{"error": "POST JSON only"})
			return
		}
		var in struct {
			Name    string   `json:"name"`
			Options []string `json:"options"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		if err := c.saveHandOption(in.Name, in.Options); err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		reply(200, map[string]string{"saved": in.Name})
	})
	mux.HandleFunc("/api/env", func(w http.ResponseWriter, r *http.Request) { // saves one chosen value; never overwrites a name already set
		w.Header().Set("Content-Type", "application/json")
		reply := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
		if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(405, map[string]string{"error": "POST JSON only"})
			return
		}
		var in struct{ Name, Value string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		if err := c.saveEnvValue(in.Name, in.Value); err != nil {
			reply(409, map[string]string{"error": err.Error()})
			return
		}
		reply(200, map[string]string{"saved": in.Name})
	})
	mux.HandleFunc("/api/describe", func(w http.ResponseWriter, r *http.Request) { // the page's description becomes its spine
		w.Header().Set("Content-Type", "application/json")
		reply := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
		if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(405, map[string]string{"error": "POST JSON only"})
			return
		}
		var in struct{ Page, Description string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		if strings.TrimSpace(in.Description) == "" {
			reply(400, map[string]string{"error": "write the description first"})
			return
		}
		s, err := c.BuildSpine(in.Page, strings.TrimSpace(in.Description))
		if err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		reply(200, struct {
			Spine
			Missing []string `json:"missing"` // what the spine still lacks for a test
		}{s, spineGaps(s)})
	})
	mux.HandleFunc("/api/inventory", func(w http.ResponseWriter, r *http.Request) { // what the crawl has on a page, to tick
		w.Header().Set("Content-Type", "application/json")
		items, err := c.pageInventory(r.URL.Query().Get("page"))
		if err != nil {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		json.NewEncoder(w).Encode(items)
	})
	mux.HandleFunc("/api/pick", func(w http.ResponseWriter, r *http.Request) { // the ticked items join the spine
		w.Header().Set("Content-Type", "application/json")
		reply := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
		if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(405, map[string]string{"error": "POST JSON only"})
			return
		}
		var in struct {
			Page  string
			Items []InventoryItem
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		s, err := c.PickItems(in.Page, in.Items)
		if err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		reply(200, struct {
			Spine
			Missing []string `json:"missing"`
		}{s, spineGaps(s)})
	})
	mux.HandleFunc("/api/reopen", func(w http.ResponseWriter, r *http.Request) { // ask an answered spine item again
		w.Header().Set("Content-Type", "application/json")
		reply := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
		if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(405, map[string]string{"error": "POST JSON only"})
			return
		}
		var in struct{ Page, ID string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		s, err := c.ReopenSpine(in.Page, in.ID)
		if err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		reply(200, s)
	})
	mux.HandleFunc("/api/answer", func(w http.ResponseWriter, r *http.Request) { // one answer to a spine question
		w.Header().Set("Content-Type", "application/json")
		reply := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
		if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(405, map[string]string{"error": "POST JSON only"})
			return
		}
		var in struct{ Page, ID, Answer string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		s, err := c.AnswerSpine(in.Page, in.ID, in.Answer)
		if err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		reply(200, s)
	})
	return mux
}

const designPage = `<!doctype html><html lang=en><head><meta charset=utf-8><meta name=viewport content="width=device-width,initial-scale=1">
<title>Draft cases · {{APP}}</title>
<style>
body{font:14px system-ui;margin:0;padding:14px;color:#1a1a1a;background:#fff}
textarea{width:100%;min-height:110px;box-sizing:border-box;font:14px system-ui;padding:8px;border:1px solid #bbb;border-radius:6px}
#slash{display:none;position:absolute;left:0;top:100%;z-index:5;width:min(420px,100%);max-height:240px;overflow:auto;background:#fff;color:#111;border:1px solid #888;border-radius:6px;box-shadow:0 4px 12px #0003}
#slash div{padding:5px 10px;cursor:pointer;font:13px system-ui}#slash div:hover,#slash div.on{background:#dfe6ff}
button{font:14px system-ui;padding:7px 14px;border-radius:6px;border:1px solid #888;background:#fff;cursor:pointer}
button.go{background:#2857d6;border-color:#2857d6;color:#fff}button:disabled{opacity:.45;cursor:not-allowed}
.card{border:1px solid #ccc;border-radius:8px;padding:10px 12px;margin:10px 0}
.ok{color:#17773b;font-weight:600}.bad{color:#b42318;font-weight:600}
small{color:#666}ol,ul{margin:4px 0 4px 20px;padding:0}
#msg{margin:8px 0;color:#444}
@media (prefers-color-scheme: dark){body{color:#eee;background:#16181d}textarea,button{background:#1f2229;color:#eee;border-color:#555}.card{border-color:#444}small,#msg{color:#aaa}}
</style></head><body>
<p><b>Draft test cases from a requirement</b> <small>The drafts are checked against this app's crawl; nothing is saved until you press Save.</small></p>
<div style="position:relative"><textarea id=req placeholder="Page: /Tarjetas&#10;The Tarjetas page shows the buttons &quot;Agregar&quot; and &quot;Procesar&quot;."></textarea><div id=slash></div></div>
<p><button class=go id=draft onclick=draft()>Draft cases</button> <button id=save onclick=save() disabled>Save passing drafts to cases/</button></p>
<div class=card><b>Page</b> <small>the pages the crawl knows: picking one sets the requirement's Page line. In the requirement, type / to insert a name this page shows</small><div><select id=pageSel onchange=pickPage()></select></div></div>
<div class=card><b>Describe this page</b> <small>what the page does, in any words. The fields, buttons and dropdown options it names are checked against the crawl; what the crawl does not have becomes a question beside its input</small><textarea id=desc placeholder="e.g. This page charges big-ticket orders: a 10-digit order number, a store dropdown with Suburbia or Liverpool, and it shows the results at the end"></textarea><div><button onclick=describe()>Save description</button></div></div>
<div class=card><b>What the page has</b> <small>tick what this page uses; ticked items join the spine as matched, and anything the crawl lacks becomes a question</small><div id=inv>Choose a page to see its inventory.</div><div><button onclick=addPicked()>Add ticked</button></div></div>
<div class=card><div id=msgBox></div><b>Inputs</b> <small>what the app shows: pick a value, or type one, then save it to .env (a name already in .env is never overwritten)</small><div id=inputsBody></div></div>
<div id=msg></div><div id=out></div>
<script>
const $=id=>document.getElementById(id);
let allInputs=[], allSweeps=[], allLocators={}, allSpines=[], qsNow=[], slashAt=-1, slashItems=[];
async function loadInputs(){
  try{
    const r=await fetch('api/inputs'); const j=await r.json();
    if(!r.ok){$('msg').textContent=j.error;return}
    allInputs=j.inputs; allSweeps=j.sweeps||[]; allLocators=j.locators||{}; allSpines=j.spines||[];
    const keep=$('pageSel').value; // a refresh after a save keeps the page that was picked
    $('pageSel').innerHTML='<option value="">(choose a page)</option>'+j.pages.map(p=>'<option>'+esc(p)+'</option>').join('');
    $('pageSel').value=keep;
    renderInputs();
  }catch(e){$('msg').textContent='could not load the pages and inputs: '+e.message}
}
// the inputs of the page picked above: only that page's fields, grouped by tab; its values-only entries folded below
function renderInputs(){
  const page=$('pageSel').value;
  if(!page){$('inputsBody').innerHTML='<p><small>Choose a page above to see its inputs.</small></p>';$('msgBox').innerHTML='';return}
  let mine=allInputs.filter(i=>i.page===page);
  qsNow=openQs(page);
  const sw=allSweeps.find(v=>v.page===page);
  const prevMsg=$('msgSel')?$('msgSel').value:'';
  $('msgBox').innerHTML=sw?'<b>'+esc(sw.control)+'</b> <small>pick a message to see only the fields it shows</small><div><select id=msgSel onchange=renderInputs()><option value="">(all fields)</option>'+sw.messages.map(m=>'<option value="'+esc(m.name)+'">'+esc(m.name)+'</option>').join('')+'</select></div>':'';
  if(sw&&$('msgSel'))$('msgSel').value=prevMsg;
  const msg=sw?prevMsg:'';
  if(sw&&msg) mine=mine.filter(i=>(!i.shownWhen||i.shownWhen.includes(msg))&&!(i.hiddenWhen||[]).includes(msg));
  if(!mine.length){$('inputsBody').innerHTML='<p><small>No inputs on '+esc(page)+(msg?' for this message':'')+'.</small></p>';return}
  const groups={}, values={};
  let k=0;
  mine.forEach(i=>{
    const key=i.group||'the page';
    const target=i.labelled?groups:values;
    (target[key]=target[key]||[]).push(inputRow(i,k++));
  });
  let html='';
  Object.keys(groups).sort().forEach(g=>{
    html+='<details open><summary><b>'+esc(g)+'</b> ('+groups[g].length+')</summary>'+groups[g].join('')+'</details>';
  });
  const nValues=Object.values(values).reduce((a,b)=>a+b.length,0);
  if(nValues){
    html+='<details><summary><b>values only, not fields</b> ('+nValues+') · the crawl took these for names; name them in the requirement if you need them</summary>';
    Object.keys(values).sort().forEach(g=>{ html+='<div><small>'+esc(g)+'</small></div>'+values[g].join(''); });
    html+='</details>';
  }
  const nIncomplete=mine.filter(i=>i.incomplete).length;
  const loose=qsNow.filter(q=>!mine.some(i=>sameName(i.name,q.name)));
  const sp=allSpines.find(x=>x.page===page);
  const said=sp&&sp.description?'<div class=card><small>the description you wrote:</small><div>'+esc(sp.description)+'</div></div>':'';
  const top=loose.length?said+'<div class=card><b>Questions for this page</b> <small>the description names these; the crawl does not have them</small>'+loose.map(q=>'<div><small>'+esc(q.kind)+'</small> <div class=bad>? '+esc(q.question)+'</div>'+questionChoice(q)+'</div>').join('')+'</div>':'';
  const done=answeredQs(page);
  const answered=done.length?'<details class=card><summary><b>Answered</b> <small>'+done.length+' item(s); reopen one to ask it again with fresh choices</small></summary>'+done.map(q=>'<div><small>'+esc(q.id)+' '+esc(q.kind)+'</small> '+esc(q.said||q.name)+' → <b>'+esc(q.answer)+'</b> <button onclick="reopenQ(\''+esc(q.id)+'\')">Reopen</button></div>').join('')+'</details>':'';
  $('inputsBody').innerHTML=answered+(nIncomplete?'<p class=bad>'+nIncomplete+' input'+(nIncomplete>1?'s':'')+' on this page need a look (marked ⚠)</p>':'<p><small>every input here has what it needs</small></p>')+top+html;
}
function optionsEditor(i,k){
  if(i.field!=='combobox')return '';
  const opts=(i.options||[]).join('\n');
  return '<details><summary><small>options'+(i.handEntered?' (typed by hand)':'')+'</small></summary>'
    +'<textarea id="o'+k+'" rows="4" placeholder="one option per line">'+esc(opts)+'</textarea>'
    +'<div><button onclick="saveOptions('+k+',\''+esc(i.name).replace(/\\/g,'\\\\')+'\')">Save options</button></div></details>';
}
async function saveOptions(k,name){
  const lines=$('o'+k).value.split('\n');
  try{
    const r=await post('api/options',{name:name,options:lines});
    $('msg').textContent='saved the options of '+name;
    loadInputs();
  }catch(e){$('msg').textContent=e.message}
}
const norm=s=>String(s).toLowerCase().normalize('NFD').replace(/[̀-ͯ]/g,'');
function sameName(a,b){a=norm(a);b=norm(b);return a===b||(a.length>=4&&b.length>=4&&(a.includes(b)||b.includes(a)))}
function openQs(page){const s=allSpines.find(x=>x.page===page);return s?(s.items||[]).filter(i=>i.status==='question'):[]}
function answeredQs(page){const s=allSpines.find(x=>x.page===page);return s?(s.items||[]).filter(i=>i.answer&&i.status!=='question'):[]}
async function reopenQ(id){
  if(!confirm('Ask '+id+' again? Its answer is cleared.'))return;
  try{await post('api/reopen',{page:$('pageSel').value,id:id});$('msg').textContent='reopened '+id;loadInputs()}catch(e){$('msg').textContent=e.message}
}
function questionChoice(q){return '<div><select id="a'+esc(q.id)+'">'+(q.options||[]).map(o=>'<option>'+esc(o)+'</option>').join('')+'</select> <button onclick="answerQ(\''+esc(q.id)+'\')">Answer</button></div>'}
async function answerQ(id){
  try{
    await post('api/answer',{page:$('pageSel').value,id:id,answer:$('a'+id).value});
    $('msg').textContent='answered '+id; loadInputs();
  }catch(e){$('msg').textContent=e.message}
}
var invItems=[];
async function loadInventory(){
  const page=$('pageSel').value;
  if(!page){$('inv').textContent='Choose a page to see its inventory.';invItems=[];return}
  const r=await fetch('api/inventory?page='+encodeURIComponent(page)); const j=await r.json();
  if(!r.ok){$('inv').textContent=j.error;invItems=[];return}
  invItems=j;
  $('inv').innerHTML=j.map((it,k)=>'<div><label><input type=checkbox id=i'+k+'> '+esc(it.kind)+': '+esc(it.name)+(it.of?' <small>of '+esc(it.of)+'</small>':'')+'</label></div>').join('')||'The crawl has nothing on this page.';
}
async function addPicked(){
  const page=$('pageSel').value;
  const picks=invItems.filter((it,k)=>$('i'+k)&&$('i'+k).checked);
  if(!picks.length){$('msg').textContent='Tick at least one item first.';return}
  try{
    const s=await post('api/pick',{page:page,items:picks});
    const missing=(s.missing||[]).length?' Still missing: '+s.missing.join('; ')+'.':'';
    $('msg').textContent='Added '+picks.length+' item(s).'+missing;
    loadInputs();
  }catch(e){$('msg').textContent=e.message}
}
async function describe(){
  const page=$('pageSel').value; const text=$('desc').value.trim();
  if(!page){$('msg').textContent='Choose a page first.';return}
  if(!text){$('msg').textContent='Write the description first.';return}
  try{
    const s=await post('api/describe',{page:page,description:text});
    const n=(s.items||[]).filter(i=>i.status==='question').length;
    const missing=(s.missing||[]).length?' Still missing: '+s.missing.join('; ')+'.':'';
    $('msg').textContent='Saved the description: '+(s.items||[]).length+' item(s), '+n+' question(s) to answer.'+missing+((s.changes||[]).length?' Changed: '+s.changes.join('; '):'');
    loadInputs(); loadInventory();
  }catch(e){$('msg').textContent=e.message}
}
function inputRow(i,k){
  const opts=(i.options&&i.options.length)?i.options:(i.suggestion?[i.suggestion]:[]);
  const flag=i.incomplete?'<div class=bad>⚠ incomplete: '+esc(i.incomplete)+'</div>':'';
  const q=qsNow.find(x=>sameName(x.name,i.name));
  const ask=q?'<div class=bad>? '+esc(q.question)+'</div>'+questionChoice(q):'';
  return '<div class=card>'+flag+'<b>'+esc(i.name)+'</b> <small>'+esc(i.field)+'</small>'+(i.inEnv?' <small>· already in .env</small>':'')+'<div>'
    +'name in .env: <input id="n'+k+'" value="'+esc(i.envName)+'"'+(i.inEnv?' disabled':'')+'> '
    +'<select id="v'+k+'"><option value="">(choose)</option>'+opts.map(o=>'<option>'+esc(o)+'</option>').join('')+'</select> '
    +'<input id="t'+k+'" placeholder="or type a value"> '
    +'<button onclick="saveVal('+k+')"'+(i.inEnv?' disabled':'')+'>Save to .env</button></div>'+ask+optionsEditor(i,k)+'</div>';
}
async function saveVal(k){
  const name=$('n'+k).value.trim();
  const value=$('t'+k).value.trim()||$('v'+k).value;
  if(!name){$('msg').textContent='give the .env name first';return}
  if(!value){$('msg').textContent='choose or type a value first';return}
  if(!confirm('Save '+name+' = '+value+' to the project .env?'))return;
  try{
    const r=await post('api/env',{name:name,value:value});
    $('msg').textContent='saved '+r.saved+' in .env';
    loadInputs();
  }catch(e){$('msg').textContent=e.message}
}
// typing "/" at the start of a word opens the names this page shows; what follows filters them, Enter or a click inserts one in quotes
function hideSlash(){ slashAt=-1; $('slash').style.display='none'; }
function showSlash(){
  const f=$('req').value.slice(slashAt, $('req').selectionStart).toLowerCase();
  slashItems=(allLocators[$('pageSel').value]||[]).filter(l=>l.name.toLowerCase().includes(f)).slice(0,60);
  if(!slashItems.length){ hideSlash(); return }
  $('slash').innerHTML=slashItems.map((l,i)=>'<div class="'+(i?'':'on')+'" onmousedown="event.preventDefault();pickSlash('+i+')">'+esc(l.role)+': '+esc(l.name)+'</div>').join('');
  $('slash').style.display='block';
}
function pickSlash(i){
  const t=$('req'), caret=t.selectionStart, txt='"'+slashItems[i].name+'"';
  t.value=t.value.slice(0,slashAt)+txt+t.value.slice(caret);
  t.focus(); t.selectionStart=t.selectionEnd=slashAt+txt.length; hideSlash();
}
$('req').addEventListener('keydown', e=>{
  const t=$('req');
  if(slashAt<0){
    const prev=t.value.charAt(t.selectionStart-1);
    if(e.key==='/' && (prev===''||/\s/.test(prev))){ e.preventDefault(); slashAt=t.selectionStart; showSlash(); }
    return;
  }
  if(e.key==='Escape'){ e.preventDefault(); hideSlash(); }
  else if(e.key==='Enter' && slashItems.length){ e.preventDefault(); pickSlash(0); }
  else if(e.key===' ' || e.key==='Backspace' && t.selectionStart<=slashAt){ hideSlash(); }
});
$('req').addEventListener('input', ()=>{ if(slashAt>=0) showSlash(); });
$('req').addEventListener('blur', ()=>setTimeout(hideSlash,150));
function pickPage(){
  renderInputs(); loadInventory();
  const sp=allSpines.find(x=>x.page===$('pageSel').value); if(sp&&sp.description) $('desc').value=sp.description;
  const path=$('pageSel').value; if(!path)return;
  const req=$('req'); const line='Page: '+path;
  const lines=req.value.split('\n');
  if(lines.length&&/^Page:/i.test(lines[0].trim())) lines[0]=line; else lines.unshift(line);
  req.value=lines.join('\n');
}
loadInputs();
const esc=s=>String(s).replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
let run='';
async function post(path,body){const r=await fetch(path,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)});const j=await r.json();if(!r.ok)throw new Error(j.error||'failed');return j}
async function draft(){
  const req=$('req').value.trim(); if(!req){$('msg').textContent='Write the requirement first.';return}
  $('draft').disabled=true; $('save').disabled=true; $('out').innerHTML=''; run='';
  $('msg').textContent='Drafting... this runs on the local model and can take a minute.';
  try{
    const d=await post('api/draft',{requirement:req}); run=d.dir;
    const list=(d.drafts||[]).map(r=>'<div class=card><b>'+esc(r.draft.name)+'</b> '+(r.ok?'<span class=ok>passed</span>':'<span class=bad>rejected</span>')+(r.case?' <small>saved as '+esc(r.case)+'</small>':'')+
      '<div><small>Precondition</small> '+esc(r.draft.precondition||'(app default)')+'</div>'+
      '<ol>'+(r.draft.steps||[]).map(s=>'<li>'+esc(s)+'</li>').join('')+'</ol>'+
      '<ul>'+(r.draft.expected||[]).map(e=>'<li>'+esc(e)+'</li>').join('')+'</ul>'+
      (r.problems&&r.problems.length?'<small class=bad>'+r.problems.map(esc).join('<br>')+'</small>':'')+'</div>').join('');
    $('out').innerHTML=needsHTML(d.needs)+(list||'<p>No cases came back.</p>');
    $('msg').textContent='Model '+d.model+' · '+d.tokens+' tokens · '+(d.drafts||[]).filter(r=>r.ok).length+' of '+(d.drafts||[]).length+' passed.';
    $('save').disabled=!(d.drafts||[]).some(r=>r.ok&&!r.case);
  }catch(e){$('msg').textContent=e.message}
  $('draft').disabled=false;
}
function needsHTML(needs){
  if(!needs||!needs.length)return '';
  return '<div class=card><b>What you need to fill in</b><ul>'+needs.map(n=>{
    if(n.kind==='value')return '<li><b>'+esc(n.name)+'</b> · <span class="'+(n.status==='defined in .env'?'ok':'bad')+'">'+esc(n.status)+'</span> <small>'+esc(n.hint)+'</small></li>';
    if(n.kind==='options')return '<li><b>'+esc(n.name)+'</b> · options: '+(n.values||[]).map(esc).join(', ')+'</li>';
    return '<li><b>Table title</b> · '+(n.name?'"'+esc(n.name)+'" (confirm it)':'not named: '+esc(n.hint))+'</li>';
  }).join('')+'</ul></div>';
}
async function save(){
  if(!run)return; $('save').disabled=true; $('out').innerHTML='<p><small>saving and automating the cases…</small></p>';
  try{
    const j=await post('api/save',{run:run});
    if(!j.keys||!j.keys.length){ $('msg').textContent='Nothing to save: every passing draft is saved already.'; $('out').innerHTML=''; return }
    $('msg').textContent='Saved to cases/: '+j.keys.join(', ')+'.';
    $('out').innerHTML='<b>Automated</b>'+(j.runs||[]).map(r=>'<div>'+esc(r.key)+(r.title?' · '+esc(r.title):'')+' — <b>'+esc(r.status)+'</b>'+(r.detail&&r.detail.length?' <small>'+esc(r.detail.join(' · '))+'</small>':'')+'</div>').join('');
  }catch(e){$('msg').textContent=e.message; $('save').disabled=false}
}
</script></body></html>`

// automateSaved: a case saved in cases/ gets the same steps the poll gives it: read it, store it, automate it.
func (c Config) automateSaved(key string) Run {
	issues, err := localIssues(c.localCaseDir(), key)
	if err == nil && len(issues) == 0 {
		err = fmt.Errorf("cases/%s.md was not found after saving", key)
	}
	if err == nil {
		_, err = c.Ingest(issues[0])
	}
	if err != nil {
		return Run{Key: key, Intent: "automate", Tier: "T4-review", Status: "needs-review", Detail: []string{err.Error()}}
	}
	return c.Route(key, "automate")
}
