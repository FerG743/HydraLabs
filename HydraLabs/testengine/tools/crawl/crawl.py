#!/usr/bin/env python3
"""Read-only crawler: every reachable page of a web app -> every interactive element with its best locator.

Why Python and not Go: it uses the same Playwright engine the generated tests run on, so a locator recorded here is
resolved by exactly the code that will use it later.

Read-only by construction: every non-GET request is aborted, links that look like logout/delete are never followed,
and clicks are limited to --safe-clicks (open a combobox/tab to record its options, then Escape). Typed values in the
login are never written to events or output (they come from ENV: tokens, same convention as the framework's CSVs).

    python3 crawl.py --base-url http://host:3000 --out appmap/App.crawl.json --events out/crawl/events.jsonl \
        [--paths /cobro_ordenes,/ordenes] [--max-pages 25] [--safe-clicks] [--headed] [--slow 150] [--video DIR] [--login login.json] [--env-file .env]

--slow MS reveals the found elements one at a time (boxes + locator labels, colored by quality) for showing people; the viewer is
`hydra crawl --watch :8099`, and --headed also shows the real browser scrolling along.

login.json: [{"fill": "#user", "value": "ENV:CORREO_ADMIN"}, {"fill": "#pw", "value": "ENV:MI_PASSWORD"}, {"click": "button[type=submit]"}]
"""
import argparse, hashlib, json, os, re, sys, tempfile, time
from urllib.parse import urljoin, urlparse, urldefrag

from playwright.sync_api import sync_playwright

AVOID = re.compile(r"logout|log-out|signout|sign-out|salir|cerrar.?sesi|delete|eliminar|borrar|remove", re.I)
GENERATED_PART = re.compile(r"[0-9A-Z]{20,}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}|\d{5,}")  # ULID, UUID, db ids in a testid
UNSTABLE_ID = re.compile(r"^(radix-|react-|headlessui-|mui-|\d)|[:«»]|\d{4,}")  # generated ids (React useId :R..: or «r..») change between builds

EXTRACT = """() => {
  const sel = 'a[href],button,input,select,textarea,[role=combobox],[role=tab],[role=checkbox],[role=switch],[role=radio],[role=menuitem],[role=option],[role=link],[role=button]';
  const implicit = {A:'link',BUTTON:'button',SELECT:'combobox',TEXTAREA:'textbox'};
  const itype = {checkbox:'checkbox',radio:'radio',button:'button',submit:'button',file:'button',number:'spinbutton',range:'slider'};
  const vis = e => { const r = e.getBoundingClientRect(), s = getComputedStyle(e);
    return r.width > 0 && r.height > 0 && s.visibility !== 'hidden' && s.display !== 'none'; };
  const ownName = e => {  // a name the page gives the element itself (what Playwright's role selectors also see)
    const a = e.getAttribute('aria-label'); if (a) return a.trim();
    const lb = e.getAttribute('aria-labelledby');
    if (lb) { const t = lb.split(/\\s+/).map(i => (document.getElementById(i)||{}).innerText||'').join(' ').trim(); if (t) return t; }
    if (e.id) { const l = document.querySelector('label[for="'+CSS.escape(e.id)+'"]'); if (l && l.innerText.trim()) return l.innerText.trim(); }
    const wl = e.closest('label'); if (wl && wl.innerText.trim()) return wl.innerText.trim();
    return '';
  };
  // a typed field's value is what it holds, never its name ("0002"); only a button-like input is named by its value
  const valueName = e => e.tagName === 'INPUT' && ['button','submit','reset'].includes(e.type) ? e.value : '';
  const nameOf = e => ownName(e) ||
    (e.getAttribute('placeholder') || e.innerText || e.getAttribute('title') || e.getAttribute('alt') || valueName(e) || '').trim().replace(/\\s+/g,' ').slice(0,80);
  // a field whose <label> sits right before it but is not attached (no for=): the label, not its current value, names it
  const nearLabel = (e, role) => {
    const p = e.previousElementSibling, control = ['INPUT','SELECT','TEXTAREA'].includes(e.tagName) || role === 'combobox';
    return control && !ownName(e) && p && p.tagName === 'LABEL' && !p.htmlFor ? p.innerText.trim().replace(/\\s+/g,' ').slice(0,80) : '';
  };
  // a field captioned by the small text right after it (<input><div>Numero_Tienda (BCD, 4 hex)</div>): that text names it
  const caption = (e, role) => {
    const n = e.nextElementSibling, typed = ['INPUT','TEXTAREA'].includes(e.tagName) && role !== 'button';
    if (!typed || ownName(e) || e.getAttribute('placeholder') || !n || n.matches(sel) || n.querySelector(sel)) return '';
    const t = (n.innerText || '').trim().replace(/\\s+/g,' ');
    return t.length > 0 && t.length <= 80 ? t : '';
  };
  const out = [];
  document.querySelectorAll(sel).forEach(e => {
    if (!vis(e)) return;
    const tag = e.tagName; let role = e.getAttribute('role') || implicit[tag];
    if (tag === 'INPUT') role = e.getAttribute('role') || itype[e.type] || 'textbox';
    const b = e.getBoundingClientRect();
    const near = nearLabel(e, role), cap = near ? '' : caption(e, role);
    out.push({rect: {x: b.left + scrollX, y: b.top + scrollY, w: b.width, h: b.height}, tag: tag.toLowerCase(), role: role || null, name: near || cap || nameOf(e), id: e.id || null,
      byLabel: near ? true : undefined, byCaption: cap ? true : undefined,
      testid: e.getAttribute('data-testid') || e.getAttribute('data-test') || e.getAttribute('data-qa') || null,
      type: e.getAttribute('type'), placeholder: e.getAttribute('placeholder'), href: e.getAttribute('href'),
      disabled: e.disabled === true || e.getAttribute('aria-disabled') === 'true',
      expanded: e.getAttribute('aria-expanded'), login: e.dataset.hydraLogin || undefined,
      nameAttr: e.dataset.hydraLogin ? e.getAttribute('name') : undefined});
  });
  return out;
}"""


# Marks the sign-in form's three elements (data-hydra-login) so EXTRACT + best_locator describe them like any other.
# One visible password field; the user field is the last text/email/tel input before it in the same form; the button
# is the one that submits that form, else a button whose text says sign in.
FIND_LOGIN = """() => {
  const vis = e => { const r = e.getBoundingClientRect(), s = getComputedStyle(e);
    return r.width > 0 && r.height > 0 && s.visibility !== 'hidden' && s.display !== 'none'; };
  const pw = [...document.querySelectorAll('input[type=password]')].filter(vis);
  if (pw.length !== 1) return pw.length ? 'several password fields (a sign-up form?)' : 'no password field on this page';
  const p = pw[0], form = p.form || p.closest('form'), scope = form || document.body;
  const texts = [...scope.querySelectorAll('input')].filter(e => vis(e) && ['text', 'email', 'tel'].includes(e.type));
  const before = texts.filter(e => e.compareDocumentPosition(p) & Node.DOCUMENT_POSITION_FOLLOWING);
  const u = before[before.length - 1];
  const words = /log ?in|sign ?in|entrar|acceder|iniciar|ingresar|continuar|continue|submit|next|siguiente/i;
  const btns = [...scope.querySelectorAll('button,input[type=submit],[role=button]')].filter(vis);
  const s = (form && btns.find(b => (b.tagName === 'BUTTON' && b.type === 'submit') || (b.tagName === 'INPUT' && b.type === 'submit')))
    || btns.find(b => words.test(b.innerText || b.value || b.getAttribute('aria-label') || ''));
  if (!u) return 'no user field before the password';
  if (!s) return 'no sign-in button';
  u.dataset.hydraLogin = 'user'; p.dataset.hydraLogin = 'password'; s.dataset.hydraLogin = 'submit';
  return '';
}"""


def find_login(page, wait_ms=30000):
    """The sign-in form on the page as login steps fields, or why it was not found. Read-only: nothing is typed."""
    try:  # a login rendered by client code appears after load; micro-frontend shells take 10-15 s in QA
        page.wait_for_selector("input[type=password]", state="visible", timeout=wait_ms)
    except Exception:
        pass
    why = page.evaluate(FIND_LOGIN)
    if why:
        return {"found": False, "why": why, "path": urlparse(page.url).path}
    els = page.evaluate(EXTRACT)
    out = {"found": True, "path": urlparse(page.url).path or "/", "weak": []}
    for el in els:
        if not el.get("login"):
            continue
        loc, strategy, stable = best_locator(el)
        if el["login"] == "password" and strategy not in ("testid", "id"):
            stable = False  # the one visible password field: input[type=password] says so better than a role guess
        if stable and sum(1 for e in els if best_locator(e)[0] == loc) > 1:
            stable = False  # role + name shared with another element: not a locator
        if not stable:
            loc = {"password": "input[type=password]"}.get(el["login"]) or (f'{el["tag"]}[name="{el["nameAttr"]}"]' if el.get("nameAttr") else loc)
            if el["login"] != "password" and not el.get("nameAttr"):
                out["weak"].append(el["login"])
        out[{"user": "userField", "password": "passwordField", "submit": "submit"}[el["login"]]] = loc
    return out


def path_under(base, url):
    """url's path relative to the base URL (an app under /app: /app/login -> /login); None when outside it."""
    b, u = urlparse(base), urlparse(url)
    bp, up = b.path.rstrip("/"), u.path
    if b.netloc != u.netloc or (up != bp and not up.startswith(bp + "/")):
        return None
    return up[len(bp):] or "/"


def detect_login(a):
    """--detect-login: open the app (it usually redirects to its sign-in page) and print the form's locators."""
    base = a.base_url.rstrip("/")
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=True)
        page = browser.new_page()
        page.route("**/*", lambda route, req: route.continue_() if req.method == "GET" else route.abort())  # read-only
        tried = []
        for path in dict.fromkeys([a.login_path or "/", "/login"]):  # the given (or home) page, then the usual one
            try:
                page.goto(base + path, wait_until="domcontentloaded", timeout=20000)
                try:
                    page.wait_for_load_state("networkidle", timeout=5000)
                except Exception:
                    pass
            except Exception as e:
                tried.append(f"{path}: {type(e).__name__}")
                continue
            r = find_login(page)
            if r["found"]:
                browser.close()
                rel = path_under(base, page.url)
                if rel is None:  # e.g. a single sign-on page on another app: its path cannot be joined to the base URL
                    return {"found": False, "why": f"the sign-in page {page.url} is outside {base}"}
                r["path"] = rel
                return r
            tried.append(f'{r["path"]}: {r["why"]}')
        browser.close()
    return {"found": False, "why": "; ".join(tried)}


def best_locator(el):
    """Framework priority: data-testid, then a stable id, then role+accessible name, then a CSS fallback."""
    if el["testid"] and not GENERATED_PART.search(el["testid"]):
        return f'[data-testid="{el["testid"]}"]', "testid", True
    if el["id"] and not UNSTABLE_ID.search(el["id"]):
        return f'#{el["id"]}', "id", True
    if el.get("byLabel"):  # named by the label next to it, which role selectors cannot see: reach it through that label
        if '"' not in el["name"]:  # XPath compares the label's whole text: :text-is misses "Formato_Negocio <span>(EBCDIC, 4 hex)</span>"
            target = f'self::{el["tag"]}' if el["tag"] in ("input", "select", "textarea") else f'@role="{el["role"]}"'
            return f'xpath=//label[normalize-space(.)="{el["name"]}"]/following-sibling::*[1][{target}]', "label", True
        target = el["tag"] if el["tag"] in ("input", "select", "textarea") else f'[role={el["role"]}]'
        return f'label:text-is("{el["name"].replace(chr(34), chr(92) + chr(34))}") + {target}', "label", True
    if el.get("byCaption") and not ('"' in el["name"] and "'" in el["name"]):  # no accessible name: reach it through the caption
        q = "'" if '"' in el["name"] else '"'  # XPath has no escapes: quote with the mark the caption does not use
        return f'xpath=//{el["tag"]}[following-sibling::*[1][normalize-space(.)={q}{el["name"]}{q}]]', "caption", True
    if el["role"] and el["name"]:
        return f'role={el["role"]}[name="{el["name"].replace(chr(34), chr(92) + chr(34))}"]', "role+name", True
    if el["testid"]:  # only a testid with a record id in it: works here, not after a data reset or in another environment
        return f'[data-testid="{el["testid"]}"]', "testid", False
    css = el["tag"] + (f'[type="{el["type"]}"]' if el["type"] else "")
    return css, "css-fallback", False  # not unique and not meaningful: flagged so nobody trusts it blindly


GREEN, BLUE, ORANGE = "#16a34a", "#2563eb", "#ea580c"  # stable id/testid | role+name | weak or not unique


def color_of(el):
    if not el["stable"]:
        return ORANGE
    return GREEN if el["strategy"] in ("testid", "id") else BLUE


def label_of(el):
    return el["locator"] if el["strategy"] in ("testid", "id") else f'{el["role"]} "{el["name"][:22]}"'


DRAW = """(items) => { for (const [r, color, label] of items) {
  const d = document.createElement('div'); d.className = '__hydra';
  d.style.cssText = `position:absolute;left:${r.x}px;top:${r.y}px;width:${r.w}px;height:${r.h}px;border:2px solid ${color};background:${color}22;z-index:2147483647;pointer-events:none;box-sizing:border-box`;
  const l = document.createElement('span'); l.textContent = label;
  l.style.cssText = `position:absolute;left:-2px;top:-15px;font:10px/13px monospace;color:#fff;background:${color};padding:0 3px;white-space:nowrap;max-width:240px;overflow:hidden`;
  d.appendChild(l); document.body.appendChild(d); } }"""


def draw(page, els, slow_ms, ev, shots):
    """Boxes + locator labels over what the crawler found. With slow_ms they appear one by one (and as events), so a
    person watching the real browser or the viewer sees the elements being discovered; otherwise all at once."""
    items = [(el["rect"], color_of(el), label_of(el)) for el in els if el["rect"]["w"] > 0 and el["rect"]["h"] > 0]
    if not slow_ms:
        page.evaluate(DRAW, items)
        return
    for n, (el, item) in enumerate(zip([e for e in els if e["rect"]["w"] > 0 and e["rect"]["h"] > 0], items), 1):
        page.evaluate(DRAW, [item])
        page.evaluate("(y) => window.scrollTo(0, Math.max(0, y - 280))", el["rect"]["y"])  # follow the element (a headed browser scrolls too)
        live = n % 3 == 0 or n == len(items)  # an interim picture every few elements keeps the viewer in step
        if live:  # viewport-sized on purpose: a full page of 90 elements shrinks the labels to nothing
            page.screenshot(path=os.path.join(shots, "live.png"))
        ev.emit("element", url=page.url, role=el["role"], name=el["name"][:40], locator=el["locator"], strategy=el["strategy"],
                stable=el["stable"], color=item[1], live=live, n=n, of=len(items))
        page.wait_for_timeout(slow_ms)


def resolve_env(v):
    if not (isinstance(v, str) and v.startswith("ENV:")):
        return v
    if v[4:] not in os.environ:  # never type the token itself into a form
        sys.exit(f"login: {v[4:]} is not set (add it to the --env-file)")
    return os.environ[v[4:]]


def load_env(path):
    for line in open(path, encoding="utf-8") if path and os.path.exists(path) else []:
        k, sep, v = line.strip().partition("=")
        if sep and not k.startswith("#"):
            os.environ.setdefault(k.strip(), v.strip())


class Events:
    def __init__(self, path):
        self.f = open(path, "w", encoding="utf-8") if path else None

    def emit(self, kind, **data):
        line = {"t": round(time.time(), 2), "kind": kind, **data}
        if self.f:
            self.f.write(json.dumps(line, ensure_ascii=False) + "\n")
            self.f.flush()
        print(f"[{kind}] " + " ".join(f"{k}={v}" for k, v in data.items() if k != "shot"), file=sys.stderr)


def record_options(page, el, ev):
    """--safe-clicks: open a combobox/tab just to read its options, then close it. Never selects anything."""
    loc = el["locator"]
    err = None
    for _ in range(2):  # a first click can miss while the page is still settling
        try:
            try:
                page.locator(loc).first.click(timeout=2000)
            except Exception:  # a generated id (":R5u…:") is not a CSS selector: open it by its accessible name instead
                try:
                    page.get_by_role("combobox", name=el["name"], exact=True).first.click(timeout=2000)
                except Exception:  # a custom dropdown whose accessible name is not its text: match the text it shows
                    page.locator("[role=combobox]", has_text=el["name"]).first.click(timeout=2000)
            opts = []
            for wait in (250, 1000):  # options fetched when the list opens arrive late
                page.wait_for_timeout(wait)
                opts = [t.strip() for t in page.get_by_role("option").all_inner_texts() if t.strip()][:40]
                if opts:
                    break
            page.keyboard.press("Escape")
            if not opts:
                el["options_note"] = "opened, but it showed no options (they may depend on another field)"
                ev.emit("note", url=page.url, text=f"{el['name']}: opened, but no options showed")
            return opts
        except Exception as e:
            err = e
            page.wait_for_timeout(500)
    el["options_note"] = f"could not open it ({type(err).__name__}): its locator may not reach it"
    ev.emit("note", url=page.url, text=f"could not open {loc}: {type(err).__name__}")  # a failed peek is information, not an error
    return []


def remeasure(els, fresh, field="rect"):
    """Each element's box (into field) as the page stands now, matched to a fresh scan by what it is (tag, role, name,
    id) and, among equals, by order. One the fresh scan no longer has gets an empty box."""
    key = lambda e: (e.get("tag"), e.get("role"), e.get("name"), e.get("id"))
    now = {}
    for f in fresh:
        now.setdefault(key(f), []).append(f["rect"])
    for el in els:
        rects = now.get(key(el))
        el[field] = rects.pop(0) if rects else {"x": 0, "y": 0, "w": 0, "h": 0}


def annotate(els, page=None):
    """Locator, stability and uniqueness for each element of a scan (a locator that matches several is not stable).
    A repeated control (ten "Ver" buttons, seven carousel dots) gets its position among the visible ones: unique, but
    still weak, since rows have no identity of their own. With the page, the position is checked against what Playwright
    counts; a count that differs (hidden copies, a looser name match) leaves the control not unique rather than wrong."""
    for el in els:
        el["locator"], el["strategy"], el["stable"] = best_locator(el)
    count = {}
    for el in els:
        count[el["locator"]] = count.get(el["locator"], 0) + 1
    seen = {}
    for el in els:
        loc, n = el["locator"], count[el["locator"]]
        el["unique"] = n == 1
        el["stable"] = el["stable"] and el["unique"]
        if n == 1:
            continue
        i = seen[loc] = seen.get(loc, -1) + 1
        if page is not None and positional_count(page, loc) == n:
            el["locator"], el["strategy"], el["unique"], el["repeat"] = f"{loc} >> visible=true >> nth={i}", "nth", True, [i, n]
    return els


def positional_count(page, loc):
    try:
        return page.locator(f"{loc} >> visible=true").count()
    except Exception:  # a selector Playwright cannot parse: no position is given
        return -1


def state_of(els):
    """The named fields, dropdowns and buttons of a scan, as (role, name) pairs with their enabled state."""
    out = {}
    for e in els:
        if e.get("name") and e["role"] in ("textbox", "combobox", "button"):
            out[(e["role"], e["name"])] = e.get("expanded")
    return out


def diff_scans(before, after):
    """What an action changed on the form: fields that appeared, disappeared, or changed their state."""
    adds = sorted(f"{r}:{n}" for (r, n) in after if (r, n) not in before)
    removes = sorted(f"{r}:{n}" for (r, n) in before if (r, n) not in after)
    changes = sorted(f"{r}:{n}" for (r, n) in after if (r, n) in before and before[(r, n)] != after[(r, n)])
    return {"adds": adds, "removes": removes, "changes": changes}


SEND_WORDS = re.compile(r"enviar|send|submit|procesar|process|pagar|pay|guardar|save|confirm", re.I)


def open_control(page, el):
    """Open a dropdown by its stored locator, else by its accessible name, else by its label. A dropdown's accessible
    name is often the value it shows ("LV — Liverpool"), so the label is the last try."""
    try:
        page.locator(el["locator"]).first.click(timeout=2000)
        return
    except Exception:
        pass
    try:
        page.get_by_role("combobox", name=el["name"], exact=True).first.click(timeout=2000)
        return
    except Exception:
        pass
    page.get_by_label(el["name"], exact=True).first.click(timeout=2000)


def sweep_dropdown(page, control, scan, ev, revealed):
    """Select each option of one dropdown, rescan the form, and record what that option changed. Only the dropdown and its
    options are clicked: a button that sends or saves is never pressed (SEND_WORDS guards the options too).
    revealed gets, per option, the element records of the fields it added (so the page can keep them)."""
    loc = next((e for e in scan() if e["role"] == "combobox" and e["name"] == control), None)
    if loc is None:
        return None
    baseline = state_of(scan())
    opts = []
    for attempt in (1, 2):  # a first click can miss while the page is still settling
        try:
            open_control(page, loc)
            page.wait_for_timeout(250)
            opts = [t.strip() for t in page.get_by_role("option").all_inner_texts() if t.strip()][:60]
            page.keyboard.press("Escape")
            break
        except Exception as e:
            if attempt == 2:
                ev.emit("note", url=page.url, text=f"sweep: could not open {control}: {type(e).__name__}")
                return None
            page.wait_for_timeout(500)
    result = {"control": control, "baseline": sorted(f"{r}:{n}" for (r, n) in baseline), "options": {}}
    for opt in opts:
        if SEND_WORDS.search(opt):
            result["options"][opt] = {"skipped": "looks like a send or save, not a selection"}
            continue
        try:
            open_control(page, loc)
            page.get_by_role("option", name=opt, exact=True).first.click(timeout=2000)
            page.wait_for_timeout(300)
        except Exception as e:
            result["options"][opt] = {"error": type(e).__name__}
            continue
        now = scan()
        result["options"][opt] = diff = diff_scans(baseline, state_of(now))
        revealed[opt] = [e for e in now if f'{e["role"]}:{e["name"]}' in diff["adds"]]
    return result


def try_sweep(page, specs, scan, ev, revealed):
    """The sweep for this page's dropdown, if one was asked for and it is on screen now; otherwise None."""
    for spec in specs:
        path_spec, _, control = spec.partition("=")
        if control and urlparse(page.url).path == path_spec and any(e["role"] == "combobox" and e["name"] == control for e in scan()):
            return sweep_dropdown(page, control, scan, ev, revealed)
    return None


# buttons the crawler never presses: they start a server or a job, send or add or remove records, download, or change the theme or session
PANEL_SKIP = re.compile(r"\b(iniciar|start|detener|stop|agregar|add|eliminar|delete|borrar|remove|subir|upload|descargar|download|"
                        r"exportar|export|pausar|pause|salir|logout|modo|mode|tema|theme|idioma|language)\b|cerrar sesi", re.I)


def open_panels(page, els, ev, depth=2):
    """Open each button that reveals more of the form (Diccionario, Config, Configurar servidor, and what those open, down to
    depth), record what appears with under_button, read its dropdowns while open, and close it again. A button that starts,
    sends, adds, removes, downloads or changes the theme is never pressed; each one skipped is logged."""
    seen = {(e["role"], e["name"]) for e in els}

    def open_one(b, level):
        if SEND_WORDS.search(b["name"]) or PANEL_SKIP.search(b["name"]):
            ev.emit("skip", url=page.url, text=f"not opened: {b['name']} (starts, sends, adds or changes something)")
            return
        try:
            page.get_by_role("button", name=b["name"], exact=True).first.click(timeout=2000)
            page.wait_for_timeout(400)
        except Exception as e:
            ev.emit("note", url=page.url, text=f"could not open {b['name']}: {type(e).__name__} {str(e).splitlines()[0][:160]}")
            return
        new = []
        for e in annotate(page.evaluate(EXTRACT), page):
            if e.get("name") and (e["role"], e["name"]) not in seen:
                seen.add((e["role"], e["name"]))
                e["under_button"] = b["name"]
                new.append(e)
        for e in new:  # a dropdown in a panel is read even when its locator is not unique: record_options falls back to its name
            if e["role"] == "combobox":
                e["options"] = record_options(page, e, ev)
        els.extend(new)
        if level < depth:
            for nb in [e for e in new if e["role"] == "button" and e["stable"]]:
                open_one(nb, level + 1)
        page.keyboard.press("Escape")
        page.wait_for_timeout(250)

    for b in [e for e in els if e["role"] == "button" and e.get("name") and e.get("stable") and not e.get("under_tab")]:
        page.keyboard.press("Escape")  # close whatever the last button left open
        open_one(b, 1)


def pick_sweep(els):
    """The dropdown worth sweeping when none was asked for: the one with the most recorded options (two or more), or None."""
    combos = [e for e in els if e["role"] == "combobox" and e.get("name") and len(e.get("options") or []) >= 2]
    return max(combos, key=lambda e: len(e["options"]))["name"] if combos else None


def mark_sweep(els, sweep, revealed):
    """Keep on the page what its sweep shows: a field only some options add is listed with shown_when (those options),
    and a field an option removes gets hidden_when (that option). The draft page filters on these, not on the sweep."""
    for opt, res in sweep["options"].items():
        for key in res.get("removes", []):
            for e in els:
                if f'{e["role"]}:{e["name"]}' == key:
                    e.setdefault("hidden_when", []).append(opt)
    have = {(e["role"], e["name"]) for e in els}
    added = {}
    for opt, elems in revealed.items():
        for e in elems:
            key = (e["role"], e["name"])
            if key in have:
                continue
            if key not in added:
                added[key] = {**e, "shown_when": []}
                els.append(added[key])
            added[key]["shown_when"].append(opt)


def should_peek(el):
    """A dropdown is opened for its options unless it is known to be open already (aria-expanded true)."""
    return el["role"] in ("combobox", "tab") and el.get("expanded") != "true" and el["stable"]


STEP_NAV = re.compile(r'^Navigate to (/\S*?)\.?$')  # the renderer's own wording (tools/jira/render_pytest.py ACTIONS)
STEP_CLICK = re.compile(r'^(?:Click|Press) "(.+?)"\.?$')
STEP_DOWNLOAD = re.compile(r'^(?:Click|Press) "(.+?)" and capture the downloaded file\.?$', re.I)
STEP_UPLOAD = re.compile(r'^Upload (?:that|the) file\b', re.I)


def clickable(page, name):
    """The one visible tab, button, link or menu item with exactly this name; None if there is none or several."""
    for role in ("tab", "button", "link", "menuitem"):
        loc = page.get_by_role(role, name=name, exact=True)
        if loc.count() == 1 and loc.is_visible():
            return loc
    return None


LOOPBACK = {"127.0.0.1", "localhost", "::1"}


def load_writes(path):
    """The owning team's write permission for this app. No file, or allow_writes false: the crawl stays read-only.
    {"allow_writes": true, "hosts": ["127.0.0.1", "qa-minframe.example"]}: writes may reach only these hosts."""
    if not path:
        return {"allow_writes": False, "hosts": [], "endpoints": []}
    cfg = json.load(open(path, encoding="utf-8"))
    hosts = [h for h in cfg.get("hosts", []) if isinstance(h, str)]
    endpoints = [e for e in cfg.get("endpoints", []) if isinstance(e, str)]  # "POST /uploadFile": one write, not its whole host
    return {"allow_writes": bool(cfg.get("allow_writes")), "hosts": hosts, "endpoints": endpoints}


def decisions_from(writes, old=()):
    """Every write endpoint the crawl saw (sent or blocked), one entry per method+host+path, for the team to decide:
    allow (add its host to the writes config), stub (a canned response in tests), or keep blocked (the default).
    A choice already recorded in `old` is kept."""
    out = {(d["method"], d["host"], d["path"]): dict(d) for d in old}  # earlier runs' endpoints stay, with their choices
    for line in writes:
        status, method, url = line.split(" ", 2)
        u = urlparse(url)
        key = (method, u.hostname or "", u.path or "/")
        if key in out:
            out[key]["status"] = status
            continue
        out[key] = {"method": method, "host": key[1], "path": key[2], "example": url, "status": status,
                    "choice": "keep_blocked", "options": ["allow", "stub", "keep_blocked"]}
    return list(out.values())


def may_write(url, login_on, write_on, hosts=(), endpoints=(), method="POST"):
    """Login steps may send forms (the crawl was pointed at this app). A walked write only to a listed host, and when the
    config names endpoints, only to those ("METHOD /path")."""
    if login_on:
        return True
    if not write_on or urlparse(url).hostname not in set(hosts):
        return False
    return not endpoints or f"{method} {urlparse(url).path or '/'}" in set(endpoints)


def read_only_route(requests, allow=lambda url, method: False):
    """Route handler: GET/HEAD/OPTIONS pass. Any other request is recorded in `requests` as sent (when allow() says so)
    or blocked (aborted): what each control really sends."""
    def handler(route, req):
        if req.method in ("GET", "HEAD", "OPTIONS"):
            return route.continue_()
        if allow(req.url, req.method):
            requests.append(f"sent {req.method} {req.url}")
            return route.continue_()
        requests.append(f"blocked {req.method} {req.url}")
        route.abort()
    return handler


def observe(page, wait_s=90):
    """The app's result tables once they stop changing and no row is still 'En proceso' (processing is asynchronous)."""
    last, waited = None, 0
    while waited <= wait_s:
        now = [t.strip()[:600] for t in page.locator("table").all_inner_texts()]
        if now and now == last and not any("En proceso" in t for t in now):
            return now
        last = now
        page.wait_for_timeout(2000)
        waited += 2
    return last or []


def walk_case(page, base, steps, settle, map_here, ev, ctx):
    """Follow a case's navigation and clicks (read-only: a click that would send a form is aborted by the route) and map
    the screen after each one. Typing and choosing are skipped: nothing is typed into the app. ctx carries what the walk
    records: the requests each click sent or blocked, the downloads it captured, and (with --allow-writes, only to the hosts the team listed)
    the upload of a captured file and the result a write click left on screen."""
    for text in steps:
        t = text.replace("`", "").strip()
        nav, click = STEP_NAV.match(t), STEP_CLICK.match(t)
        download, upload = STEP_DOWNLOAD.match(t), STEP_UPLOAD.match(t)
        new_writes, observed = None, None
        try:
            if nav:
                settled = settle(base + nav.group(1))
            elif download and not AVOID.search(download.group(1)):
                target = clickable(page, download.group(1))
                if target is None:
                    ev.emit("skip", text=f"{t} nothing clickable has that exact name on this screen")
                    continue
                with page.expect_download(timeout=20000) as d:
                    target.click(timeout=5000)
                dl = d.value
                path = os.path.join(ctx["dir"], dl.suggested_filename)
                dl.save_as(path)
                ctx["files"].append(path)
                settled = settle()
            elif upload:
                if not (ctx["allow"] and ctx["files"]):
                    ev.emit("skip", text=f"{t} not uploaded (needs --allow-writes and a captured file)")
                    continue
                page.locator("input[type='file']").first.set_input_files(ctx["files"][-1])
                settled = settle()
            elif click and not AVOID.search(click.group(1)):
                target = clickable(page, click.group(1))
                if target is None:
                    ev.emit("skip", text=f"{t} nothing clickable has that exact name on this screen")
                    continue
                before = len(ctx["writes"])
                ctx["ok"]["on"] = ctx["allow"]  # a write goes through only when allowed: the local app, by explicit flag
                try:
                    target.click(timeout=5000)
                finally:
                    ctx["ok"]["on"] = False
                settled = settle()
                new_writes = ctx["writes"][before:]
                if ctx["allow"] and new_writes:
                    observed = observe(page)
            else:
                ev.emit("skip", text=f"{t} not walked (only navigation, safe clicks and captured uploads)")
                continue
        except Exception as e:
            ev.emit("error", text=f"{t} {type(e).__name__}")
            continue
        map_here(settled, after=t, writes=new_writes, observed=observed)


def crawl(a):
    load_env(a.env_file)
    ev = Events(a.events)
    base = a.base_url.rstrip("/")
    origin = urlparse(base).netloc
    shots = os.path.join(os.path.dirname(a.events or a.out), "shots")
    os.makedirs(shots, exist_ok=True)
    queue = [base + p for p in (a.paths.split(",") if a.paths else ["/"])]
    seen, pages = set(), []
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=not a.headed)
        # --video: Playwright records the crawler's own browser (scrolling, boxes appearing with --slow); saved when the context closes
        context = browser.new_context(viewport={"width": 1280, "height": 800},
                                      **({"record_video_dir": a.video, "record_video_size": {"width": 1280, "height": 800}} if a.video else {}))
        page = context.new_page()
        login_now = {"on": False}  # the crawl is read-only; only the login steps may send forms (connection, sign-in)
        writes_cfg = load_writes(a.writes_config)
        if a.allow_writes and not writes_cfg["allow_writes"]:
            raise SystemExit("--allow-writes requiere --writes-config con \"allow_writes\": true (el equipo dueño de la app lo decide)")
        allow_writes = a.allow_writes and writes_cfg["allow_writes"]
        writes = []  # every non-GET the page sent or tried to send, listed on the step that caused it
        write_ok = {"on": False}  # set only around a walked click when --allow-writes
        page.route("**/*", read_only_route(writes, lambda url, method: may_write(
            url, login_now["on"], write_ok["on"], writes_cfg["hosts"], writes_cfg["endpoints"], method)))

        def settle(url=None):
            # DOM ready is required; network quiet is best effort: a third-party tracker that never answers
            # (e.g. an analytics beacon blocked on this network) must not cost the whole page
            if url:
                page.goto(url, wait_until="domcontentloaded", timeout=20000)
            try:
                page.wait_for_load_state("networkidle", timeout=5000)
                return True
            except Exception:
                return False  # mapped anyway, but the page says so: content loaded by those requests may be missing

        if a.login:
            settle(base + (a.login_path or "/"))
            login_now["on"] = True
            for step in json.load(open(a.login, encoding="utf-8")):
                if "fill" in step:
                    page.fill(step["fill"], resolve_env(step["value"]))
                    ev.emit("login", action="fill", selector=step["fill"], value="***")  # never the value
                elif "select" in step:
                    page.select_option(step["select"], resolve_env(step["value"]))
                    ev.emit("login", action="select", selector=step["select"])
                elif "wait" in step:  # the POS screen loads its data after sign-in; settle() returns too early
                    page.wait_for_timeout(step["wait"])
                elif "keypad" in step:  # on-screen keypad: click each character of the value (it ignores typed text)
                    for ch in resolve_env(step["keypad"]):
                        page.click(f'role=button[name="{ch}"]')
                    ev.emit("login", action="keypad", value="***")
                else:
                    page.click(step["click"])
                    ev.emit("login", action="click", selector=step["click"])
            login_now["on"] = False
            settle()
        def map_here(settled, after=None, writes=None, observed=None):
            """Every element on screen now -> a page entry of the app map (after: the case step that revealed it)."""
            els = annotate(page.evaluate(EXTRACT), page)
            # the page as a person lands on it, before the crawl opens tabs and panels (an app may remember the last one):
            # the board boxes the element a draft step names on it, so picture and boxes are taken at the same moment
            clean = f"{len(pages):02d}-clean.png"
            page.evaluate("() => window.scrollTo(0, 0)")
            page.screenshot(path=os.path.join(shots, clean), full_page=True)
            remeasure(els, page.evaluate(EXTRACT), "at")
            sweep, revealed = None, {}
            if a.safe_clicks:
                # tabs (e.g. Adquiriente / Emisor) reveal their own dropdowns: select each one (a view switch, not a write),
                # keep what appears under it, then select the tab that was selected at the start again
                # the tab the page opens on: the one marked selected, else the first tab (apps that mark the active tab in CSS only)
                first = next((e for e in els if e["role"] == "tab" and e.get("selected") == "true"), None) or next((e for e in els if e["role"] == "tab"), None)
                seen_keys = {(e["role"], e["name"]) for e in els}
                for tab in [e for e in els if e["role"] == "tab" and e["stable"] and e.get("selected") != "true"]:
                    try:
                        page.get_by_role("tab", name=tab["name"], exact=True).first.click(timeout=2000)
                        page.wait_for_timeout(300)
                    except Exception as e:
                        ev.emit("note", url=page.url, text=f"could not select tab {tab['name']}: {type(e).__name__}")
                        continue
                    under = annotate(page.evaluate(EXTRACT), page)
                    if sweep is None:  # the sweep runs while the tab that holds its dropdown is selected
                        sweep = try_sweep(page, a.sweep, lambda: annotate(page.evaluate(EXTRACT), page), ev, revealed)
                    if sweep is None and a.safe_clicks and not a.no_auto_sweep and not a.sweep:
                        for el in under:  # none asked for: this tab's busiest dropdown, while the tab is still selected
                            if el["role"] == "combobox" and el.get("name"):
                                el["options"] = record_options(page, el, ev)
                        control = pick_sweep(under)
                        if control:
                            sweep = try_sweep(page, [f"{urlparse(page.url).path}={control}"], lambda: annotate(page.evaluate(EXTRACT), page), ev, revealed)
                    for el in under:
                        if (el["role"], el["name"]) not in seen_keys:
                            seen_keys.add((el["role"], el["name"]))
                            el["under_tab"] = tab["name"]
                            els.append(el)
                if first is not None:
                    try:
                        page.get_by_role("tab", name=first["name"], exact=True).first.click(timeout=2000)
                    except Exception:
                        pass
                open_panels(page, els, ev)
                for el in els:
                    if should_peek(el) and "options" not in el:
                        el["options"] = record_options(page, el, ev)
            if sweep is None:  # a dropdown that is on the first view (no tab to select)
                sweep = try_sweep(page, a.sweep, lambda: annotate(page.evaluate(EXTRACT), page), ev, revealed)
            if sweep is None and a.safe_clicks and not a.no_auto_sweep and not a.sweep:  # none asked for: the page's busiest dropdown
                control = pick_sweep(els)
                if control:
                    sweep = try_sweep(page, [f"{urlparse(page.url).path}={control}"], lambda: annotate(page.evaluate(EXTRACT), page), ev, revealed)
            if sweep:
                mark_sweep(els, sweep, revealed)
            sig = hashlib.sha1("|".join(sorted(f'{e["role"]}:{e["name"]}:{e["id"]}' for e in els)).encode()).hexdigest()[:10]
            shot = f"{len(pages):02d}.png"
            if a.slow:
                page.wait_for_timeout(a.slow * 4)  # let the page be seen before the boxes start appearing
            draw(page, els, a.slow, ev, shots)
            page.evaluate("() => window.scrollTo(0, 0)")
            page.screenshot(path=os.path.join(shots, shot), full_page=True)
            page.evaluate("() => document.querySelectorAll('.__hydra').forEach(e => e.remove())")
            for i, el in enumerate(els):  # a picture of each element (shots/NN-iii.png) for the site map; the rest stay text
                r = el.get("rect")
                if r and r["w"] > 0 and r["h"] > 0 and i < 200:
                    name = f"{shot[:-4]}-{i:03d}.png"
                    try:
                        page.screenshot(path=os.path.join(shots, name), full_page=True,
                                        clip={"x": r["x"], "y": r["y"], "width": r["w"], "height": r["h"]})
                        el["pic"] = name
                    except Exception:  # shortcut: an element Playwright cannot clip keeps its text row only, no picture
                        pass
            for el in els:  # where it is on the clean picture; one revealed later, or with no size, has no box there
                r = el.pop("at", None) or {}
                el["rect"] = {k: round(r[k]) for k in "xywh"} if r.get("w") and r.get("h") else None
            pages.append({"url": page.url, "title": page.title(), "hash": sig, "shot": shot, "clean": clean, "settled": settled, "elements": els,
                          "headings": [h.strip() for h in page.locator("h1,h2,h3").all_inner_texts() if h.strip()][:10],
                          **({"after": after} if after else {}), **({"writes": writes} if writes else {}), **({"observed": observed} if observed else {}),
                          **({"sweep": sweep} if sweep else {})})
            by = {}
            for el in els:
                by[el["strategy"]] = by.get(el["strategy"], 0) + 1
            ev.emit("page", url=page.url, title=page.title(), elements=len(els), strategies=by, shot=shot, settled=settled)
            return els

        if a.guide:  # walk one case's steps instead of following links: what a tab or button reveals gets mapped too
            ctx = {"writes": writes, "ok": write_ok, "allow": allow_writes, "dir": tempfile.mkdtemp(prefix="crawl-dl-"), "files": []}
            walk_case(page, base, json.load(open(a.guide, encoding="utf-8")), settle, map_here, ev, ctx)
            queue = []
        reuse = bool(a.login)  # after sign-in, the page already on screen is not reloaded: on some apps (the POS) that drops the session
        while queue and len(pages) < a.max_pages:
            url = urldefrag(queue.pop(0))[0]
            if url in seen:
                continue
            seen.add(url)
            try:
                # reuse it only when it is the page asked for; any other first path (/orders after landing on /home) is opened
                settled = settle(None if reuse and urldefrag(page.url)[0] == url else url)
                reuse = False
                if urldefrag(page.url)[0] in seen - {url}:  # a redirect to a page already mapped (back to /home, or to the login)
                    continue
                seen.add(urldefrag(page.url)[0])
            except Exception as e:
                ev.emit("error", url=url, text=f"{type(e).__name__}")
                continue
            els = map_here(settled)
            for el in els:
                if el["href"] and not AVOID.search(el["href"] + " " + el["name"]):
                    nxt = urldefrag(urljoin(page.url, el["href"]))[0]
                    if urlparse(nxt).netloc == origin and nxt not in seen and not nxt.lower().endswith((".pdf", ".zip", ".csv")):
                        queue.append(nxt)
                elif el["href"]:
                    ev.emit("skip", url=el["href"], text="looks destructive or leaves the session; not followed")
        video = page.video.path() if a.video else None
        context.close()  # flushes the recording
        browser.close()
    if video:
        os.makedirs(a.video, exist_ok=True)
        final = os.path.join(a.video, time.strftime("crawl-%Y%m%d-%H%M%S.webm"))
        os.replace(video, final)
        ev.emit("video", path=final, mb=round(os.path.getsize(final) / 1e6, 1))
    old = json.load(open(a.out, encoding="utf-8")) if os.path.exists(a.out) else {}
    out = {"baseUrl": base, "crawledAt": time.strftime("%Y-%m-%dT%H:%M:%S"), "readOnly": True, "pages": pages,
           "decisions": decisions_from(writes, old.get("decisions", []))}
    if a.guide and old:  # a walk adds to the app map; a page it mapped again replaces the old entry
        merged = {(pg["url"], pg.get("after")): pg for pg in old["pages"] + pages}  # same screen again: the newest wins
        out = {**old, "pages": list(merged.values()), "decisions": decisions_from(writes, old.get("decisions", []))}
    os.makedirs(os.path.dirname(os.path.abspath(a.out)), exist_ok=True)
    json.dump(out, open(a.out, "w", encoding="utf-8"), indent=1, ensure_ascii=False)
    total = sum(len(pg["elements"]) for pg in pages)
    weak = sum(1 for pg in pages for e in pg["elements"] if not e["stable"])
    shared = sum(1 for pg in pages for e in pg["elements"] if not e.get("unique", True))  # repeats Playwright counted differently
    ev.emit("done", pages=len(pages), elements=total, weak=weak, shared=shared, out=a.out)
    return out


if __name__ == "__main__":
    ap = argparse.ArgumentParser()
    ap.add_argument("--base-url", required=True)
    ap.add_argument("--out", default="")
    ap.add_argument("--events", default="")
    ap.add_argument("--paths", default="")
    ap.add_argument("--max-pages", type=int, default=25)
    ap.add_argument("--safe-clicks", action="store_true")
    ap.add_argument("--sweep", action="append", default=[], help="PATH=Control: select each option of that dropdown and record what changes")
    ap.add_argument("--no-auto-sweep", action="store_true", help="with --safe-clicks, do not sweep the busiest dropdown when no --sweep is given")
    ap.add_argument("--headed", action="store_true")
    ap.add_argument("--video", default="", metavar="DIR", help="record the crawl as a .webm video into DIR")
    ap.add_argument("--slow", type=int, default=0, metavar="MS", help="reveal elements one at a time, MS apart (for showing people)")
    ap.add_argument("--login", default="")
    ap.add_argument("--login-path", default="")
    ap.add_argument("--env-file", default="")
    ap.add_argument("--allow-writes", action="store_true", help="a walked write (upload, submit) really runs: needs --writes-config")
    ap.add_argument("--writes-config", default="", metavar="JSON",
                    help='the owning team\'s write permission: {"allow_writes": true, "hosts": ["127.0.0.1"]}. Without it, read-only.')
    ap.add_argument("--guide", default="", help="JSON list of one case's steps: walk them instead of following links, add to --out")
    ap.add_argument("--detect-login", action="store_true", help="only find the sign-in form and print its locators as JSON")
    args = ap.parse_args()
    if args.detect_login:
        print(json.dumps(detect_login(args)))
    elif not args.out:
        ap.error("--out is required")
    else:
        crawl(args)
