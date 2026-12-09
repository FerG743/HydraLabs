package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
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
	mux.HandleFunc("/api/runs", func(w http.ResponseWriter, r *http.Request) { // the earlier draft runs, newest first, to reopen
		type row struct {
			Run         string `json:"run"`
			Drafts      int    `json:"drafts"`
			Pass        int    `json:"pass"`
			Saved       int    `json:"saved"`
			Requirement string `json:"requirement"`
		}
		paths, _ := filepath.Glob(filepath.Join(c.Out, "design", "*", "design.json"))
		sort.Sort(sort.Reverse(sort.StringSlice(paths))) // folder names are timestamps
		rows := []row{}
		for _, p := range paths {
			d, err := c.LoadDesign(filepath.Dir(p))
			if err != nil {
				continue
			}
			rw := row{Run: filepath.Base(filepath.Dir(p)), Drafts: len(d.Drafts), Requirement: d.Requirement}
			for _, x := range d.Drafts {
				if x.OK {
					rw.Pass++
				}
				if x.Case != "" {
					rw.Saved++
				}
			}
			rows = append(rows, rw)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(rows)
	})
	mux.HandleFunc("/api/run", func(w http.ResponseWriter, r *http.Request) { // one earlier run, to read, edit and save
		w.Header().Set("Content-Type", "application/json")
		dir := filepath.Join(c.Out, "design", filepath.Base(r.URL.Query().Get("run"))) // inside this project's design folder
		d, err := c.LoadDesign(dir)
		if err != nil {
			w.WriteHeader(404)
			json.NewEncoder(w).Encode(map[string]string{"error": "no such run"})
			return
		}
		d.Dir = dir
		json.NewEncoder(w).Encode(d)
	})
	mux.HandleFunc("/api/recheck", func(w http.ResponseWriter, r *http.Request) { // a person's edits, judged again without the model
		w.Header().Set("Content-Type", "application/json")
		reply := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
		if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(405, map[string]string{"error": "POST JSON only"})
			return
		}
		var in struct {
			Run    string  `json:"run"`
			Drafts []Draft `json:"drafts"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		d, err := c.Recheck(filepath.Join(c.Out, "design", filepath.Base(in.Run)), in.Drafts) // inside this project's design folder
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
			Run     string   `json:"run"`
			IDs     []string `json:"ids"`     // only these drafts; none = every passing one
			Confirm []string `json:"confirm"` // these keep their expected results "to confirm" until a first run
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
		for i := range d.Drafts {
			if slices.Contains(in.Confirm, d.Drafts[i].ID) && d.Drafts[i].Case == "" {
				d.Drafts[i].Confirm = true
			}
		}
		keys, err := c.saveDrafts(&d, in.IDs...)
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
	mux.HandleFunc("/api/observed", func(w http.ResponseWriter, r *http.Request) { // what a to-confirm case's first run saw appear
		w.Header().Set("Content-Type", "application/json")
		key := r.URL.Query().Get("key")
		if !caseFile.MatchString(key + ".md") {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]string{"error": "not a case key"})
			return
		}
		b, err := os.ReadFile(filepath.Join(c.bundleDir(key), "observed.json"))
		if err != nil {
			w.WriteHeader(404)
			json.NewEncoder(w).Encode(map[string]string{"error": key + " has no first run recorded yet: run it, then pick"})
			return
		}
		w.Write(b)
	})
	mux.HandleFunc("/api/confirm", func(w http.ResponseWriter, r *http.Request) { // the person's picks become the expected results
		w.Header().Set("Content-Type", "application/json")
		reply := func(code int, v any) { w.WriteHeader(code); json.NewEncoder(w).Encode(v) }
		if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(405, map[string]string{"error": "POST JSON only"})
			return
		}
		var in struct {
			Key   string      `json:"key"`
			Picks []string    `json:"picks"` // lines the page showed: "The page shows ..."
			Rows  []resultRow `json:"rows"`  // rows whose value a person knows stays: "The "label" row shows "value"."
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		if err := c.confirmExpected(in.Key, in.Picks, in.Rows); err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		reply(200, map[string]any{"key": in.Key})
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
	// the pictures /api/where names
	mux.Handle("/shots/", http.StripPrefix("/shots/", http.FileServer(http.Dir(filepath.Join(c.Out, "crawl", "shots")))))
	mux.HandleFunc("/api/where", func(w http.ResponseWriter, r *http.Request) { // the element a draft step names, on the page picture
		w.Header().Set("Content-Type", "application/json")
		cr, err := c.loadCrawl()
		name := stepTarget(r.URL.Query().Get("step"))
		if err != nil || cr == nil || name == "" {
			w.WriteHeader(404)
			json.NewEncoder(w).Encode(map[string]string{"error": "no element named in this step"})
			return
		}
		at, ok := whereIs(cr, c.cleanShots(), r.URL.Query().Get("page"), name)
		if !ok {
			w.WriteHeader(404)
			json.NewEncoder(w).Encode(map[string]string{"error": "the crawl has no " + name + " on this page"})
			return
		}
		json.NewEncoder(w).Encode(at)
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
		var in struct {
			Name, Value string
			Change      bool // the person chose to replace a value already set (the board asks them first)
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
			reply(400, map[string]string{"error": err.Error()})
			return
		}
		save := c.saveEnvValue
		if in.Change {
			save = c.changeEnvValue
		}
		if err := save(in.Name, in.Value); err != nil {
			reply(409, map[string]string{"error": err.Error()})
			return
		}
		reply(200, map[string]string{"saved": in.Name})
	})
	mux.HandleFunc("/api/envvalues", func(w http.ResponseWriter, r *http.Request) { // the values of the [NAME]s a draft uses
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(c.envValues(strings.Split(r.URL.Query().Get("names"), ",")))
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
.where .shot{max-height:360px;overflow:auto;border:1px solid #ccc;border-radius:6px;margin-top:4px}.where .shot>div{position:relative}.where .shot img{width:100%;display:block}
.where .hl{position:absolute;border:3px solid #e33;background:#e3333322;border-radius:4px;box-shadow:0 0 0 4000px #0004;pointer-events:none}.where .pic{max-width:100%;border:3px solid #e33;border-radius:4px;margin-top:4px}
.card li{cursor:pointer}.datarow input{width:auto!important;min-width:240px}
.card input{width:100%;box-sizing:border-box;font:14px system-ui;padding:4px 8px;margin:2px 0}.card textarea{min-height:0}#msg{font-weight:600}
.ok{color:#17773b;font-weight:600}.bad{color:#b42318;font-weight:600}
small{color:#666}ol,ul{margin:4px 0 4px 20px;padding:0}
#msg{margin:8px 0;color:#444}
@media (prefers-color-scheme: dark){body{color:#eee;background:#16181d}textarea,button{background:#1f2229;color:#eee;border-color:#555}.card{border-color:#444}small,#msg{color:#aaa}}
</style></head><body>
<p><b>Draft test cases from a requirement</b> <small>The drafts are checked against this app's crawl; nothing is saved until you press Save.</small></p>
<div style="position:relative"><textarea id=req placeholder="Page: /Tarjetas&#10;The Tarjetas page shows the buttons &quot;Agregar&quot; and &quot;Procesar&quot;."></textarea><div id=slash></div></div>
<p><button class=go id=draft onclick=draft()>Draft cases</button> <button id=recheck onclick=recheck() disabled>Recheck edits</button> <button id=save onclick=save(null) disabled>Save passing drafts to cases/</button></p>
<p><small>Earlier drafts</small> <select id=runSel onchange=openRun()></select></p>
<div id=msg></div><div id=out></div>
<div class=card><b>Page</b> <small>the pages the crawl knows: picking one sets the requirement's Page line; General drafts across the pages the requirement names (on Generacion_Ordenes_BT create an order, then charge it on cobro_ordenes). In the requirement, type / to insert a name the picked page shows</small><div><select id=pageSel onchange=pickPage()></select></div></div>
<div class=card><b>Describe this page</b> <small>what the page does, in any words. The fields, buttons and dropdown options it names are checked against the crawl; what the crawl does not have becomes a question beside its input</small><textarea id=desc placeholder="e.g. This page charges big-ticket orders: a 10-digit order number, a store dropdown with Suburbia or Liverpool, and it shows the results at the end"></textarea><div><button onclick=describe()>Save description</button></div></div>
<div class=card><b>What the page has</b> <small>tick what this page uses; ticked items join the spine as matched, and anything the crawl lacks becomes a question</small><div id=inv>Choose a page to see its inventory.</div><div><button onclick=addPicked()>Add ticked</button></div></div>
<div class=card><b>Data</b> <small>the values cases type and the locators tests use are set up per page in the <b>Set up data</b> tab</small><div id=dataNote></div><div id=inputsBody></div></div>
<script>
const $=id=>document.getElementById(id);
let allInputs=[], allSweeps=[], allLocators={}, allSpines=[], qsNow=[], slashAt=-1, slashItems=[];
async function loadInputs(){
  try{
    const r=await fetch('api/inputs'); const j=await r.json();
    if(!r.ok){$('msg').textContent=j.error;return}
    allInputs=j.inputs; allSweeps=j.sweeps||[]; allLocators=j.locators||{}; allSpines=j.spines||[];
    const keep=$('pageSel').value; // a refresh after a save keeps the page that was picked
    $('pageSel').innerHTML='<option value="">General: no one page (name the pages in the requirement)</option>'+j.pages.map(p=>'<option>'+esc(p)+'</option>').join('');
    $('pageSel').value=keep;
    renderInputs();
  }catch(e){$('msg').textContent='could not load the pages and inputs: '+e.message}
}
// the pages a requirement is about: the page picked above, else the pages it names, in the order it names them
// ("Generacion_Ordenes_BT" or "generacion ordenes bt")
function namedPages(){
  if($('pageSel').value)return [$('pageSel').value];
  const req=$('req').value.toLowerCase(), at=[];
  [...$('pageSel').options].map(o=>o.value).filter(p=>p&&p!=='/').forEach(p=>{
    const w=p.slice(1).toLowerCase(), i=Math.max(req.indexOf(w),req.indexOf(w.replace(/_/g,' ')));
    if(i>=0)at.push([i,p]);
  });
  return at.sort((a,b)=>a[0]-b[0]).map(x=>x[1]);
}
// what those pages still lack before a case can type into them: fields with no value in .env (from the Data tab)
let dataPages=[], noteShown='';
async function loadData(){ try{const r=await fetch('../data/api/data'); if(r.ok)dataPages=await r.json()}catch(e){} noteShown=''; dataNote() }
function dataNote(){
  const pages=namedPages(), key=pages.join('|'); if(key===noteShown)return; noteShown=key;
  if(!pages.length){$('dataNote').innerHTML='<p><small>Name the pages in the requirement (or choose one above) to see whether their data is set up.</small></p>';return}
  $('dataNote').innerHTML=pages.map(p=>{const d=dataPages.find(x=>x.page===p); if(!d||!d.inputs)return '';
    const open='<button onclick="openPageData(\''+esc(p)+'\')">Set up '+esc(p)+'</button>';
    return d.ready===d.inputs?'<div><small class=ok>'+esc(p)+': every field has data</small> '+open+'</div>':
      '<div class=bad><small>'+esc(p)+': '+(d.inputs-d.ready)+' of '+d.inputs+' fields have no data yet. Set them up first, or a case can only type what the requirement says.</small> '+open+'</div>'}).join('');
}
function openPageData(p){ if(parent&&parent.openPageData)parent.openPageData(p); else open('../data/#'+encodeURIComponent(p)) }
$('req').addEventListener('input',dataNote);
window.addEventListener('focus',loadData); // back from the Data tab: what was set there shows here
// the picked page's open questions (from its description) and the answered ones
function renderInputs(){
  dataNote();
  const page=$('pageSel').value;
  if(!page){$('inputsBody').innerHTML='';qsNow=[];return}
  qsNow=openQs(page);
  const mine=allInputs.filter(i=>i.page===page);
  const loose=qsNow.filter(q=>!mine.some(i=>sameName(i.name,q.name)));
  const asked=qsNow.filter(q=>mine.some(i=>sameName(i.name,q.name)));
  const sp=allSpines.find(x=>x.page===page);
  const said=sp&&sp.description?'<div class=card><small>the description you wrote:</small><div>'+esc(sp.description)+'</div></div>':'';
  const all=loose.concat(asked);
  const top=all.length?said+'<div class=card><b>Questions for this page</b> <small>the description names these</small>'+all.map(q=>'<div><small>'+esc(q.kind)+'</small> <div class=bad>? '+esc(q.question)+'</div>'+questionChoice(q)+'</div>').join('')+'</div>':'';
  const done=answeredQs(page);
  const answered=done.length?'<details class=card><summary><b>Answered</b> <small>'+done.length+' item(s); reopen one to ask it again with fresh choices</small></summary>'+done.map(q=>'<div><small>'+esc(q.id)+' '+esc(q.kind)+'</small> '+esc(q.said||q.name)+' → <b>'+esc(q.answer)+'</b> <button onclick="reopenQ(\''+esc(q.id)+'\')">Reopen</button></div>').join('')+'</details>':'';
  $('inputsBody').innerHTML=answered+top;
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
  const path=$('pageSel').value, req=$('req'), lines=req.value.split('\n'), had=lines.length&&/^Page:/i.test(lines[0].trim());
  if(!path){if(had)lines.shift();req.value=lines.join('\n');return} // general: the pages the requirement names, in its order
  const line='Page: '+path;
  if(had) lines[0]=line; else lines.unshift(line);
  req.value=lines.join('\n');
}
loadInputs(); loadRuns(); loadData();
const esc=s=>String(s).replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
let run='';
async function post(path,body){const r=await fetch(path,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)});const j=await r.json();if(!r.ok)throw new Error(j.error||'failed');return j}
async function draft(){
  const req=$('req').value.trim(); if(!req){$('msg').textContent='Write the requirement first.';return}
  $('draft').disabled=true; $('save').disabled=true; $('recheck').disabled=true; $('out').innerHTML=''; run=''; needs=[];
  $('msg').textContent='Drafting... this runs on the local model and can take a minute.';
  try{
    const d=await post('api/draft',{requirement:req}); run=d.dir; needs=d.needs||[];
    showRun(d,'Model '+d.model+' · '+d.tokens+' tokens · '); loadRuns(d.dir);
  }catch(e){$('msg').textContent='No drafts: '+e.message}
  $('draft').disabled=false;
}
let needs=[];
async function loadRuns(pick){
  try{
    const rows=await (await fetch('api/runs')).json();
    $('runSel').innerHTML='<option value="">('+rows.length+' earlier runs: pick one to read or edit)</option>'+rows.map(r=>
      '<option value="'+esc(r.run)+'">'+esc(r.run)+' · '+r.pass+'/'+r.drafts+' pass'+(r.saved?' · '+r.saved+' saved':'')+(r.requirement?' · '+esc(r.requirement.replace(/^\s*page:.*\n?/i,'').slice(0,70)):'')+'</option>').join('');
    if(pick)$('runSel').value=pick.split('/').pop();
  }catch(e){$('msg').textContent='could not list the earlier drafts: '+e.message}
}
async function openRun(){
  const name=$('runSel').value; if(!name)return;
  const r=await fetch('api/run?run='+encodeURIComponent(name)); const d=await r.json();
  if(!r.ok){$('msg').textContent=d.error;return}
  run=d.dir; needs=d.needs||[];
  if(d.requirement)$('req').value=d.requirement;
  showRun(d,name+' · '+(d.requirement?'':'drafted before edits were kept: it can be read, not rechecked · '));
}
// where a step's element is: the crawl's picture of its page with the element boxed (the step's page is the last
// Navigate above it, else the page picked above)
function whereTa(ta){const all=ta.value.split('\n');whereFor(all,ta.value.slice(0,ta.selectionStart).split('\n').length-1,ta.closest('.card').querySelector('.where'))}
function whereLi(li,k){const card=li.closest('.card');whereFor([...card.querySelectorAll('ol li')].map(l=>l.textContent),k,card.querySelector('.where'))}
async function whereFor(steps,i,box){
  let page=$('pageSel').value;
  for(let k=i;k>=0;k--){const m=/^Navigate to \x60([^\x60]+)\x60/.exec(steps[k]||'');if(m){page=m[1];break}}
  const st=(steps[i]||'').trim(), key=page+'|'+st;
  if(box.dataset.k===key)return; box.dataset.k=key;
  if(!st||/^Navigate /.test(st)){box.innerHTML='';return}
  const r=await fetch('api/where?page='+encodeURIComponent(page)+'&step='+encodeURIComponent(st)); const w=await r.json();
  if(box.dataset.k!==key)return; // the cursor moved on while this was asked
  if(!r.ok){box.innerHTML='<small>'+esc(w.error)+'</small>';return}
  if(!w.rect){box.innerHTML='<small>'+esc(w.name)+(w.under?' shows only after '+esc(w.under):'')+'</small>'+(w.pic?'<div><img class=pic src="shots/'+encodeURIComponent(w.pic)+'" alt="'+esc(w.name)+'"></div>':'');return}
  box.innerHTML='<small>'+esc(w.name)+' on '+esc(page)+'</small><div class=shot><div><img alt="'+esc(page)+'"><span class=hl></span></div></div>';
  const im=box.querySelector('img'), hl=box.querySelector('.hl'), wrap=box.querySelector('.shot');
  im.onload=()=>{const W=im.naturalWidth,H=im.naturalHeight,x=w.rect.X,y=w.rect.Y;
    Object.assign(hl.style,{left:x/W*100+'%',top:y/H*100+'%',width:w.rect.W/W*100+'%',height:w.rect.H/H*100+'%'});
    wrap.scrollTop=Math.max(0,y/H*im.clientHeight-wrap.clientHeight/2)};
  im.src='shots/'+encodeURIComponent(w.shot);
}
// the [NAME]s a draft types or expects, with their .env values to set or change (a name a Remember step fills is
// read from the page during the run, not from .env)
async function dataFor(el){
  const card=el.closest('.card'), box=card.querySelector('.data');
  const text=[...card.querySelectorAll('textarea')].map(t=>t.value).join('\n');
  const kept=new Set([...text.matchAll(/^Remember ".+?" as \[([A-Z][A-Z0-9_]*)\]/gm)].map(m=>m[1]));
  const names=[...new Set([...text.matchAll(/\[([A-Z][A-Z0-9_]*)\]/g)].map(m=>m[1]))].filter(n=>!kept.has(n));
  if(!names.length){box.innerHTML='';return}
  if(box.dataset.k===names.join(','))return; box.dataset.k=names.join(',');
  const vals=await (await fetch('api/envvalues?names='+encodeURIComponent(names.join(',')))).json();
  box.innerHTML='<div><small>Data this case uses (from .env)</small></div>'+names.map(n=>{const v=vals[n]||{};
    return '<div class=datarow><b>'+esc(n)+'</b> <input data-name="'+esc(n)+'" data-set="'+(v.set?1:'')+'" data-old="'+esc(v.value||'')+'" value="'+esc(v.value||'')+'" placeholder="'+(v.secret?'set (hidden): type to replace':'not in .env yet: type a value')+'"> <button onclick="saveData(this)">'+(v.set?'Change':'Save to .env')+'</button></div>'}).join('')+
    (kept.size?'<div><small>read from the page during the run: '+[...kept].map(esc).join(', ')+'</small></div>':'');
}
async function saveData(b){
  const i=b.previousElementSibling, name=i.dataset.name, value=i.value.trim(), set=!!i.dataset.set;
  if(!value){$('msg').textContent='type a value for '+name+' first';return}
  if(set&&value===i.dataset.old){$('msg').textContent=name+' already is '+value;return}
  if(!confirm(set?'Change '+name+(i.dataset.old?' from '+i.dataset.old:'')+' to '+value+' in the project .env?':'Save '+name+' = '+value+' to the project .env?'))return;
  try{await post('api/env',{name:name,value:value,change:set}); $('msg').textContent=(set?'changed ':'saved ')+name+' in .env';
    i.dataset.set=1; i.dataset.old=value; b.textContent='Change'}catch(e){$('msg').textContent=e.message}
}
// each draft is editable until it is saved: one step or expected result per line, then Recheck (no model call)
function showRun(d,prefix){
  const ds=d.drafts||[];
  const list=ds.map((r,i)=>{
    const head='<b>'+esc(r.id)+'</b> '+(r.ok?'<span class=ok>passes</span>':r.stepsOk?'<span class=ok>steps pass</span>':'<span class=bad>rejected</span>')+(r.case?' <small>saved as '+esc(r.case)+'</small>':'');
    const one=(r.ok||r.stepsOk)?' <button class=one onclick="save([\''+esc(r.id)+'\'])">Save only this draft</button>':'';
    // the first run confirms them from what its last step changed; the pick list stays for a person to change them
    const conf=r.case?'':(r.ok||r.stepsOk)?'<div><label><input type=checkbox class=conf data-id="'+esc(r.id)+'"'+(r.ok?'':' checked disabled')+'> <small>Take the expected results from the first run</small></label></div>':'';
    const pick=r.case&&r.confirm?' <button onclick="pickFor(\''+esc(r.case)+'\')">Pick expected results</button><div id="pick-'+esc(r.case)+'"></div>':'';
    const probs=r.problems&&r.problems.length?'<div class=bad><small>'+r.problems.map(esc).join('<br>')+'</small></div>':'';
    if(r.case)return '<div class=card>'+head+' '+esc(r.draft.name)+pick+'<ol>'+(r.draft.steps||[]).map((s,k)=>'<li onclick="whereLi(this,'+k+')">'+esc(s)+'</li>').join('')+'</ol><div class=where></div><ul>'+(r.draft.expected||[]).map(e=>'<li>'+esc(e)+'</li>').join('')+'</ul></div>';
    return '<div class=card data-i='+i+'>'+head+one+probs+conf+
      '<div><small>Name</small><input data-f=name value="'+esc(r.draft.name)+'" oninput=edited()></div>'+
      '<div><small>Precondition</small><input data-f=precondition value="'+esc(r.draft.precondition||'')+'" oninput=edited()></div>'+
      '<div><small>Steps, one per line</small><textarea data-f=steps rows='+((r.draft.steps||[]).length+1)+' oninput=edited() onclick=whereTa(this) onkeyup=whereTa(this) onblur=dataFor(this)>'+esc((r.draft.steps||[]).join('\n'))+'</textarea><div class=where></div></div>'+
      '<div><small>Expected results, one per line</small><textarea data-f=expected rows='+((r.draft.expected||[]).length+1)+' oninput=edited() onblur=dataFor(this)>'+esc((r.draft.expected||[]).join('\n'))+'</textarea></div><div class=data></div></div>';
  }).join('');
  drafts=ds;
  $('out').innerHTML=(list||'<p>No cases came back.</p>')+needsHTML(needs);
  document.querySelectorAll('#out .card .data').forEach(dataFor); // the drafts first: the needs list can run long
  $('msg').textContent=prefix+ds.filter(r=>r.ok).length+' of '+ds.length+' pass.'+(ds.some(r=>!r.ok&&!r.case)?' Edit a rejected draft and press Recheck.':'');
  $('save').disabled=!ds.some(r=>(r.ok||r.stepsOk)&&!r.case); $('recheck').disabled=true;
}
let drafts=[];
function edited(){ $('recheck').disabled=false; $('save').disabled=true; document.querySelectorAll('button.one').forEach(b=>b.disabled=true); $('msg').textContent='Edited: press Recheck before saving.' }
function lines(t){return t.split('\n').map(s=>s.trim()).filter(Boolean)}
async function recheck(){
  if(!run)return;
  const sent=drafts.map((r,i)=>{
    const card=document.querySelector('.card[data-i="'+i+'"]'); if(!card)return r.draft;
    const f=k=>card.querySelector('[data-f='+k+']').value;
    return {name:f('name').trim(),precondition:f('precondition').trim(),steps:lines(f('steps')),expected:lines(f('expected'))};
  });
  $('recheck').disabled=true; $('msg').textContent='Rechecking...';
  try{ showRun(await post('api/recheck',{run:run,drafts:sent}),'Rechecked · ') }
  catch(e){ $('msg').textContent='Recheck failed: '+e.message; $('recheck').disabled=false }
}
function needsHTML(needs){
  if(!needs||!needs.length)return '';
  return '<details class=card><summary><b>What you need to fill in</b> ('+needs.length+')</summary><ul>'+needs.map(n=>{
    if(n.kind==='value')return '<li><b>'+esc(n.name)+'</b> · <span class="'+(n.status==='defined in .env'?'ok':'bad')+'">'+esc(n.status)+'</span> <small>'+esc(n.hint)+'</small></li>';
    if(n.kind==='options')return '<li><b>'+esc(n.name)+'</b> · options: '+(n.values||[]).map(esc).join(', ')+'</li>';
    return '<li><b>Table title</b> · '+(n.name?'"'+esc(n.name)+'" (confirm it)':'not named: '+esc(n.hint))+'</li>';
  }).join('')+'</ul></details>';
}
async function save(ids){
  if(!run)return;
  const confirm=[...document.querySelectorAll('input.conf:checked')].map(b=>b.dataset.id); // read before the cards are cleared
  $('save').disabled=true; $('out').innerHTML='<p><small>saving and automating the cases…</small></p>';
  try{
    const j=await post('api/save',ids?{run:run,ids:ids,confirm:confirm}:{run:run,confirm:confirm});
    if(!j.keys||!j.keys.length){ $('msg').textContent='Nothing to save: every passing draft is saved already.'; $('out').innerHTML=''; return }
    $('msg').textContent='Saved to cases/: '+j.keys.join(', ')+'.'; loadRuns(run);
    $('out').innerHTML='<b>Automated</b>'+(j.runs||[]).map(r=>'<div>'+esc(r.key)+(r.title?' · '+esc(r.title):'')+' — <b>'+esc(r.status)+'</b>'+(r.detail&&r.detail.length?' <small>'+esc(r.detail.join(' · '))+'</small>':'')+
      ' <button onclick="pickFor(\''+esc(r.key)+'\')">Pick expected results</button><div id="pick-'+esc(r.key)+'"></div></div>').join('');
  }catch(e){$('msg').textContent=e.message; $('save').disabled=false}
}
// the first run's new lines, to tick: the ticked ones become "The page shows ..." in the case
async function pickFor(key){
  const box=$('pick-'+key); box.innerHTML='<small>loading…</small>';
  const r=await fetch('api/observed?key='+encodeURIComponent(key)); const j=await r.json();
  if(!r.ok){box.innerHTML='<small class=bad>'+esc(j.error)+'</small>';return}
  const rows=j.rows_added||[], sq=t=>t.replace(/\s+/g,'');
  const inRows=new Set(rows.flatMap(r=>[sq(r.label),sq(r.value)])); // a row's label and value are listed once, as the row
  const ls=(j.lines_added||[]).filter(l=>!inRows.has(sq(l)));
  if(!ls.length&&!rows.length){box.innerHTML='<small class=bad>The first run saw nothing new appear after the last step.</small>';return}
  // a row's label is always safe to expect; its value only when the person knows it stays the same run after run
  box.innerHTML='<small>The draft guessed: '+(j.guesses||[]).map(esc).join(' · ')+'</small>'+
    (rows.length?'<div><b>Rows</b> <small>tick "shown" for the label, "value" only if that value never changes between runs</small></div>'+rows.map(r=>
      '<div><label><input type=checkbox class="pk" value="'+esc(r.label)+'"> shown</label> <label><input type=checkbox class="pr" data-l="'+esc(r.label)+'" data-v="'+esc(r.value)+'"> value</label> <b>'+esc(r.label)+'</b> '+esc(r.value)+'</div>').join(''):'')+
    (ls.length?'<div><b>Texts</b></div>':'')+
    ls.map(l=>'<div><label><input type=checkbox class="pk" value="'+esc(l)+'"> '+esc(l)+'</label></div>').join('')+
    '<button onclick="confirmPicks(\''+esc(key)+'\')">Use the ticked lines as expected results</button>';
}
async function confirmPicks(key){
  const box=$('pick-'+key);
  const picks=[...new Set([...box.querySelectorAll('input.pk:checked')].map(b=>b.value))];
  const rows=[...box.querySelectorAll('input.pr:checked')].map(b=>({label:b.dataset.l,value:b.dataset.v}));
  try{ await post('api/confirm',{key:key,picks:picks,rows:rows}); box.innerHTML='<small class=ok>'+esc(key)+' now expects '+(picks.length+rows.length)+' result(s); test rendered. Run it when ready.</small>' }
  catch(e){ box.insertAdjacentHTML('beforeend','<div class=bad><small>'+esc(e.message)+'</small></div>') }
}
</script></body></html>`

// confirmExpected: the "(to confirm)" expected results of cases/KEY.md give way to what the person picked
// from the first run, and the test is rendered again (not run: the person runs it when they choose).
func (c Config) confirmExpected(key string, picks []string, rows []resultRow) error {
	if !caseFile.MatchString(key + ".md") {
		return fmt.Errorf("not a case key: %q", key)
	}
	path := filepath.Join(c.localCaseDir(), key+".md")
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	md, err := confirmedCase(string(b), picks, rows)
	if err != nil {
		return fmt.Errorf("cases/%s.md: %w", key, err)
	}
	var seen observedRun // the run's page state is kept for later drafts, with what the person confirmed of it
	if raw, err := os.ReadFile(filepath.Join(c.bundleDir(key), "observed.json")); err == nil && json.Unmarshal(raw, &seen) == nil && seen.Page != "" {
		var conf []string
		for _, ln := range strings.Split(md, "\n") {
			if t := strings.TrimSpace(ln); strings.HasPrefix(t, "- The page shows ") || strings.Contains(t, `" row shows "`) {
				conf = append(conf, strings.TrimPrefix(t, "- "))
			}
		}
		if err := c.saveResult(pageResult{Page: seen.Page, After: seen.After, Lines: seen.Lines, Rows: seen.Rows, Columns: seen.Columns, Confirmed: conf}); err != nil {
			return err
		}
	}
	if err := os.WriteFile(path, []byte(md), 0o644); err != nil {
		return err
	}
	issues, err := localIssues(c.localCaseDir(), key)
	if err == nil && len(issues) == 0 {
		err = fmt.Errorf("cases/%s.md was not found", key)
	}
	if err == nil {
		_, err = c.Ingest(issues[0])
	}
	if err != nil {
		return err
	}
	os.Remove(filepath.Join(c.bundleDir(key), "observed.json"))
	r := c
	r.PortalURL = "" // render only
	if run := r.Route(key, "automate"); run.Status == "needs-review" {
		return fmt.Errorf("%s: %s", key, strings.Join(run.Detail, " · "))
	}
	return nil
}

// confirmedCase swaps the "(to confirm)" expected results of a case for the picked lines.
func confirmedCase(md string, picks []string, rows []resultRow) (string, error) {
	q := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, `"`, "'")) } // a quote would end the sentence the renderer reads
	var keep []string
	for _, p := range picks {
		if p = q(p); p != "" {
			keep = append(keep, fmt.Sprintf(`The page shows "%s".`, p))
		}
	}
	for _, r := range rows {
		if l, v := q(r.Label), q(r.Value); l != "" && v != "" {
			keep = append(keep, fmt.Sprintf(`The "%s" row shows "%s".`, l, v))
		}
	}
	if len(keep) == 0 {
		return "", fmt.Errorf("pick at least one line the page showed")
	}
	var out []string
	placed := false
	for _, ln := range strings.Split(md, "\n") {
		if strings.HasPrefix(strings.TrimSpace(ln), "- "+toConfirm) {
			if !placed {
				for _, p := range keep {
					out = append(out, "  - "+p)
				}
				placed = true
			}
			continue
		}
		out = append(out, ln)
	}
	if !placed {
		return "", fmt.Errorf("no expected result to confirm")
	}
	return strings.Join(out, "\n"), nil
}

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
