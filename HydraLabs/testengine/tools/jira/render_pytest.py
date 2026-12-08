#!/usr/bin/env python3
"""Normalized cases (*.case.json) -> README-format pytest files. Deterministic, stdlib only.

Writes, under --out:
  apps/<App>/data/<case>_data.csv        values found in the steps (one row per case)
  apps/<App>/data/expected_result.csv    test_id,expected_result for the report
  apps/<App>/locators/<app>_locators.py  selector constants (candidates, flagged TODO when guessed)
  apps/<App>/modules/<app>_module.py     one *_flujo per distinct action, built on DriverWrapper / driver.page
  tests/<App>/test_<case>.py             the scenario: business-mode steps + module calls + assertions
  utils/test_files.py, utils/network_mock.py   generic helpers (new files; nothing existing is modified)

Steps and expected results are mapped by a small grammar (ACTIONS / EXPECTED below). Whatever it cannot map is
never guessed: a pending step makes the test skip with the list; a pending expected result is reported in the
run but not asserted. Some expected results are anchored to the step they follow (ANCHORS): "stays disabled"
is true right after the bad upload, not at the end of the test. The shared locators/module files are rebuilt
from ALL given cases each run, so reruns are idempotent.

Facts confirmed against the real app survive regeneration: apps/<App>/locators.confirmed.json
  {"locators": {"INPUT_ORDER_NUMBER": "#orderNumber", ...}, "widgets": {"store": "combobox"}}
overrides the guessed values (and drops their TODO) and switches a select to a custom-combobox flow.

    python3 render_pytest.py --cases out/jira [--include-review] --app CobroOrdenes --out automation
"""
import argparse, csv, glob, io, json, os, re, shutil, unicodedata
from urllib.parse import urlparse

# ---- grammar -------------------------------------------------------------------------------
ACTIONS = [  # (regex, op) - first match wins; groups become the op's arguments
    (r'^Navigate to (/\S*?)\.?$', "nav"),
    (r'^Verify "(.+?)" is (enabled|disabled)\.?$', "state"),
    (r'^Click "(.+?)" and capture the downloaded file\.?$', "download"),
    (r'^Remember "(.+?)" as \[([A-Za-z][A-Za-z0-9_]*)\]\.?$', "remember"),  # a value the app makes, for a later step
    (r'^(?:Click|Press) "(.+?)"\.?$', "click"),
    (r'^Double-click "(.+?)"\.?$', "dblclick"),
    (r'^Upload (\S+) \(binary content, (.+?)\)\.?$', "upload_binary"),
    (r'^Upload (\S+) containing: (.+?)\.?$', "upload_csv"),
    (r'^Upload that file via the drop zone\.?$', "upload_prev"),
    (r'^Wait for the response\.?$', "wait_response"),
    (r'^Enter (.+?) (\S+?)\.?$', "fill"),
    (r'^(?:Select|Choose) "(.+?)" in "(.+?)"\.?$', "select_in"),  # a value with spaces or commas: quoted, field named after it
    (r'^Select (.+?) (\S+?)\.?$', "select"),
]
TYPED = re.compile(r'^(Enter|Select|Choose) (.+?) `([^`]+)`\.?$')  # the field, then the value as the step wrote it
TO_CONFIRM = re.compile(r"^\(to confirm\)\s*", re.I)
PRECONDITIONS = [  # searched anywhere in the precondition text
    (r'mocked to return HTTP (\d{3}) after (?:a )?([\d.]+) ?s', "mock_post"),
]
EXPECTED = [
    (r'^The "(.+?)" (?:field|dropdown) shows the (?:value entered|option chosen)\.?$', "field_value"),
    (r'^The download succeeds\.?$', "download_ok"),
    (r'^.*non-CSV file is rejected client-side and "(.+?)" stays (enabled|disabled)\.?$', "rejected_client"),
    (r'^.*\bat most (one|\d+) POST request.*$', "max_posts"),
    (r'^An error (?:toast|message|alert).* shown to the user\.?$', "error_shown"),
    (r'^The button returns to the (enabled|disabled) state with no stuck spinner\.?$', "button_ready"),
    (r'^"(.+?)" is (enabled|disabled) before .+? and (enabled|disabled) after\.?$', "state_before_after"),
    (r'^After .*\bthe order appears in "(.+?)"\.?$', "order_in_section"),
    (r'^Orders? .*\bappears?\b.*$', "numbers_visible"),
    (r'^No .*"(.+?)".* appears\.?$', "text_hidden"),
    (r'^The "(.+?)" .*disappears\.?$', "text_hidden"),
    (r'^The "(.+?)" row shows "(.+?)"\.?$', "row_value"),
    (r'^The page shows "(.+?)"\.?$', "text_visible"),
    (r'^.*\bappears in "(.+?)"\.?$', "text_visible"),
]
ANCHORS = {"rejected_client": "upload_binary"}  # expected op -> the step op it is checked right after

# items of an "Upload <file> containing: ..." step -> CSV row (order number, store)
CSV_ITEMS = re.compile(r"(?P<empty>an empty order number)"
                       r"|an unknown store \((?P<store>[^)]+)\)"
                       r"|a (?P<len>\d[\d,]*)-character order number"
                       r"|an SQL-injection string \((?P<sql>.+)\)$")


def plain(s):
    return re.sub(r"\s+", " ", s.replace("`", "")).strip()


def slug(s):
    s = unicodedata.normalize("NFKD", s).encode("ascii", "ignore").decode().lower()
    return re.sub(r"[^a-z0-9]+", "_", s).strip("_")


def app_slug(name):  # CobroOrdenes -> cobro_ordenes, PortalQA -> portal_qa; must match appSlug in cmd/hydra/router.go
    return re.sub(r"([a-z0-9])([A-Z])", r"\1_\2", name).lower()


def parse(rules, text, search=False):
    for pat, op in rules:
        m = (re.search if search else re.match)(pat, text)
        if m:
            return op, m.groups()
    return None, ()


def remembered_var(name):
    return "recordado_" + slug(name)


def value_expr(text, remembered):
    """A text an expected result looks for: a [NAME] remembered earlier in the test is that variable, else the literal."""
    m = re.fullmatch(r"\[([A-Za-z][A-Za-z0-9_]*)\]", text.strip())
    return remembered_var(m.group(1)) if m and m.group(1) in remembered else repr(text)


# ---- per-case analysis -----------------------------------------------------------------------
def analyse(case):
    token = slug(case["id"])
    steps, pending, data, remembered = [], [], {}, set()
    for s in case["steps"]:
        text = plain(s["action"])
        op, g = parse(ACTIONS, text)
        typed = TYPED.match(s["action"].strip())  # a backticked value is whole even with spaces: "Banda)" is not the option
        if typed and op in ("fill", "select"):
            g = (plain(typed.group(2)), typed.group(3))
        if op == "select_in":  # the same step as "Select <field> <value>", only the value may have spaces
            op, g = "select", (g[1], g[0])
        if op is None:
            pending.append(f"{s['n']}: {text}")
        col = None
        if op in ("fill", "select"):  # one data column per step: a second pick in the same field is its own value
            col, k = slug(g[0]), 2
            while col in data:
                col, k = f"{slug(g[0])}_{k}", k + 1
            # [NAME] is a variable in the app's .env: the CSV holds ENV:NAME, so the value never lives in the case or the CSV
            bracket = re.fullmatch(r"\[([A-Za-z][A-Za-z0-9_]*)\]", g[1].strip())
            if bracket and bracket.group(1) in remembered:  # read from the page earlier in this test: no CSV column
                col = remembered_var(bracket.group(1))
            else:
                data[col] = "ENV:" + bracket.group(1) if bracket else g[1]
        if op == "remember":
            remembered.add(g[1])
        steps.append({"n": s["n"], "text": text, "op": op, "g": g, "col": col})
    expected = []
    for e in case.get("expected", []):
        text = plain(e["text"])
        if TO_CONFIRM.match(text):  # a guess until the first run: that run records what appeared, a person picks
            expected.append({"text": text, "op": "observe", "g": ()})
            continue
        op, g = parse(EXPECTED, text)
        expected.append({"text": text, "op": op, "g": g})
    pre_op, pre_g = parse(PRECONDITIONS, plain(case.get("precondition", "")), search=True)
    return {"token": token, "steps": steps, "pending": pending, "expected": expected, "data": data, "remembered": remembered,
            "pre": {"op": pre_op, "g": pre_g}}


# ---- shared module / locators (union over all cases) -----------------------------------------
class App:
    def __init__(self, confirmed=None):
        self.locators = {}  # NAME -> (value, todo comment or "")
        self.flujos = {}    # function name -> source
        self.confirmed = (confirmed or {}).get("locators", {})  # NAME -> value verified on the real app
        self.widgets = (confirmed or {}).get("widgets", {})     # field slug -> "combobox"
        self.sections = (confirmed or {}).get("sections", {})   # role -> section title on the real page, e.g. "results"

    def loc(self, name, value, todo=""):
        self.locators.setdefault(name, (value, todo))
        return name

    def located(self, name):  # -> (selector in force, confirmed on the real app?)
        if not name:
            return None, False
        if name in self.confirmed:
            return self.confirmed[name], True
        return self.locators[name][0], False

    def flujo(self, name, src):
        self.flujos.setdefault(name, src)
        return name


def q(s):  # selector value safe inside a double-quoted role selector
    return s.replace('"', '\\"')


def page_token(path):
    """"/SPDH" -> "SPDH": the page a step is on (its last Navigate). The bridge reads it back from the locator name and
    looks only at that page's elements, so "Enviar" on one page is never another page's "Enviar 1 Orden"."""
    return slug(urlparse(path).path).upper() or "INICIO"  # the query is not another page (the bridge drops it too)


def scoped(page, name):  # SPDH__BOTON_ENVIAR; a case that never navigates keeps the plain name
    return f"{page}__{name}" if page else name


def on(page):  # the same page in function names: two pages' "Enviar" are two functions
    return f"_en_{page.lower()}" if page else ""


def button(app, label, page=None):
    return app.loc(scoped(page, f"BOTON_{slug(label).upper()}"), f"role=button[name=\"{q(label)}\"]")


def state_flujo(app, label, state, page=None):
    L, base = button(app, label, page), slug(label) + on(page)
    return app.flujo(f"verificar_{base}_{state}_flujo", f'''def verificar_{base}_{state}_flujo(driver):
    """Verifica que el botón {label} esté {'habilitado' if state == 'enabled' else 'deshabilitado'}."""
    assert driver.page.locator(L.{L}).is_{state}(), "El botón '{label}' debería estar {state}."
    add_step("El botón {label} está {state}.", "Exitoso")''')


def csv_rows(items_text, defaults):
    """'an empty order number; an unknown store (XXXX); ...' -> list of row expressions, or None if any part is unknown."""
    rows, last = [], 0
    for m in CSV_ITEMS.finditer(items_text):
        if items_text[last:m.start()].strip(" ;"):
            return None  # text between items that no rule explains
        last = m.end()
        if m.group("empty") is not None:
            rows.append('("", valid_store)')
        elif m.group("store") is not None:
            rows.append(f'(valid_order, {m.group("store")!r})')
        elif m.group("len") is not None:
            rows.append(f'("9" * {int(m.group("len").replace(",", ""))}, valid_store)')
        else:
            rows.append(f'({m.group("sql")!r}, valid_store)')
    if items_text[last:].strip(" ;.") or not rows:
        return None
    return rows if defaults.get("order_number") and defaults.get("store") else None


def build_calls(app, a, defaults):
    """-> (calls, ctx). calls = [(step dict, python call line or None)]. Registers locators/functions on the way."""
    ctx = {"has_download": False, "has_mock": False, "last_button": None, "pre_line": None, "anchor_index": {},
           "first_input": None, "click_index": {}, "page": None}
    pre = a["pre"]
    if pre["op"] == "mock_post":
        app.loc("API_POST_PATRON", "**/*", "por defecto se simulan TODOS los POST (seguro); acotar al endpoint real")
        n = app.flujo("mockear_peticion_post_flujo", '''def mockear_peticion_post_flujo(driver, status, delay_ms):
    """Simula la respuesta HTTP de las peticiones POST y las cuenta (ver utils/network_mock.py)."""
    mock = RequestMock(driver.page, L.API_POST_PATRON, "POST", status, delay_ms).install()
    add_step(f"Peticiones POST simuladas: HTTP {status} tras {delay_ms} ms.", "Exitoso")
    return mock''')
        ctx["pre_line"] = f"mock = co.{n}(driver, {int(pre['g'][0])}, {int(float(pre['g'][1]) * 1000)})"
        ctx["has_mock"] = True

    calls = []
    for i, st in enumerate(a["steps"]):
        op, g, line = st["op"], st["g"], None
        if op == "nav":
            ctx["page"] = page_token(g[0])
            n = app.flujo(f"navegar_a_{slug(g[0])}_flujo", f'''def navegar_a_{slug(g[0])}_flujo(driver):
    """Navega a {g[0]}."""
    driver.get(Config.BASE_URL.rstrip("/") + {g[0]!r})
    add_step("El sistema muestra la pantalla {g[0]}.", "Exitoso")''')
            line = f"co.{n}(driver)"
        elif op in ("click", "dblclick", "state", "download"):
            L, base = button(app, g[0], ctx["page"]), slug(g[0]) + on(ctx["page"])
            st["loc"] = L
            if op in ("click", "dblclick"):
                ctx["last_button"] = g[0]
                ctx["click_index"].setdefault(g[0], i)
            if op == "click":
                n = app.flujo(f"hacer_clic_{base}_flujo", f'''def hacer_clic_{base}_flujo(driver):
    """Clic en el botón {g[0]}."""
    DriverWrapper(driver).click(L.{L}, description="el botón {g[0]}")''')
                line = f"co.{n}(driver)"
            elif op == "dblclick":
                n = app.flujo(f"doble_clic_{base}_flujo", f'''def doble_clic_{base}_flujo(driver):
    """Doble clic en el botón {g[0]}."""
    add_step("Doble clic en el botón {g[0]}.")
    driver.page.dblclick(L.{L})''')
                line = f"co.{n}(driver)"
            elif op == "state":
                line = f"co.{state_flujo(app, g[0], g[1], ctx['page'])}(driver)"
            else:
                ctx["has_download"] = True
                n = app.flujo(f"descargar_con_{base}_flujo", f'''def descargar_con_{base}_flujo(driver, downloads_dir, file_base_name):
    """Clic en {g[0]} y guarda el archivo descargado; devuelve su ruta."""
    os.makedirs(downloads_dir, exist_ok=True)
    with driver.page.expect_download() as info:
        DriverWrapper(driver).click(L.{L}, description="el botón {g[0]}")
    download = info.value
    path = os.path.join(downloads_dir, f"{{file_base_name}}_{{download.suggested_filename}}")
    download.save_as(path)
    add_step(f"Archivo descargado: {{os.path.basename(path)}}", "Exitoso")
    return path''')
                line = f"archivo_descargado = co.{n}(driver, DOWNLOADS_DIR, CASO_ID)"
        elif op == "remember":
            n = app.flujo("recordar_valor_flujo", REMEMBER)
            line = f"{remembered_var(g[1])} = co.{n}(driver, {g[0]!r})"
        elif op == "fill":
            ctx["first_input"] = i if ctx["first_input"] is None else ctx["first_input"]
            f = slug(g[0])
            L = st["loc"] = app.loc(scoped(ctx["page"], f"INPUT_{f.upper()}"), f"role=textbox[name=\"{q(g[0])}\" i]", f"confirmar el selector del campo '{g[0]}'")
            n = app.flujo(f"capturar_{f}{on(ctx['page'])}_flujo", f'''def capturar_{f}{on(ctx['page'])}_flujo(driver, {f}):
    """Captura el campo {g[0]}."""
    DriverWrapper(driver).send_keys(L.{L}, {f}, description="el campo {g[0]}")''')
            line = f"co.{n}(driver, {st['col']})"
        elif op == "select":
            ctx["first_input"] = i if ctx["first_input"] is None else ctx["first_input"]
            f = slug(g[0])
            L = st["loc"] = app.loc(scoped(ctx["page"], f"SELECT_{f.upper()}"), f"role=combobox[name=\"{q(g[0])}\" i]", f"confirmar el selector de '{g[0]}' y si la opción va por value o por label")
            if app.widgets.get(f) == "combobox":  # custom (non-<select>) widget: open the list, pick the option
                n = app.flujo(f"seleccionar_{f}{on(ctx['page'])}_flujo", f'''def seleccionar_{f}{on(ctx['page'])}_flujo(driver, {f}):
    """Selecciona {g[0]} (combobox personalizado: abre la lista y elige la opción)."""
    add_step("Seleccionando {g[0]}.")
    driver.page.click(L.{L})
    driver.page.get_by_role("option", name={f}, exact=True).click()''')
            else:
                n = app.flujo(f"seleccionar_{f}{on(ctx['page'])}_flujo", f'''def seleccionar_{f}{on(ctx['page'])}_flujo(driver, {f}):
    """Selecciona {g[0]}."""
    add_step("Seleccionando {g[0]}.")
    driver.page.select_option(L.{L}, value={f})''')
            line = f"co.{n}(driver, {st['col']})"
        elif op in ("upload_prev", "upload_binary", "upload_csv"):
            st["loc"] = app.loc("INPUT_ARCHIVO", "input[type='file']", "confirmar el selector de la zona de carga (drop zone)")
            if op == "upload_prev":
                n = app.flujo("subir_archivo_flujo", '''def subir_archivo_flujo(driver, ruta_archivo):
    """Sube un archivo mediante la zona de carga."""
    add_step(f"Subiendo el archivo {os.path.basename(ruta_archivo)}.")
    driver.page.set_input_files(L.INPUT_ARCHIVO, ruta_archivo)''')
                line = f"co.{n}(driver, archivo_descargado)" if ctx["has_download"] else None
            elif op == "upload_binary":
                n = app.flujo("subir_archivo_binario_flujo", '''def subir_archivo_binario_flujo(driver, nombre, mime):
    """Sube un archivo binario (no CSV) mediante la zona de carga."""
    add_step(f"Subiendo el archivo binario {nombre} ({mime}).")
    driver.page.set_input_files(L.INPUT_ARCHIVO, binary_payload(nombre, mime))''')
                line = f"co.{n}(driver, {g[0]!r}, {g[1]!r})"
            else:
                rows = csv_rows(g[1], defaults)
                if rows:
                    header = [k for k in ("order_number", "store")]
                    app.loc("CSV_ENCABEZADO", header, "confirmar el encabezado con el CSV de muestra del portal")
                    n = app.flujo("subir_csv_flujo", '''def subir_csv_flujo(driver, nombre, filas):
    """Arma un CSV con las filas dadas y lo sube mediante la zona de carga."""
    add_step(f"Subiendo el CSV {nombre} con {len(filas)} filas de prueba.")
    driver.page.set_input_files(L.INPUT_ARCHIVO, csv_payload(nombre, L.CSV_ENCABEZADO, filas))''')
                    a["data"].setdefault("valid_order", defaults["order_number"])
                    a["data"].setdefault("valid_store", defaults["store"])
                    line = f"filas_{slug(g[0])} = [{', '.join(rows)}]\n    co.{n}(driver, {g[0]!r}, filas_{slug(g[0])})"
        elif op == "wait_response":
            n = app.flujo("esperar_respuesta_flujo", '''def esperar_respuesta_flujo(driver):
    """Espera a que termine la actividad de red."""
    driver.page.wait_for_load_state("networkidle")
    add_step("La respuesta del servidor fue recibida.", "Exitoso")''')
            line = f"co.{n}(driver)"
        if line is None and op is not None:  # understood, but depends on something this case does not provide
            st["op"] = None
            a["pending"].append(f"{st['n']}: {st['text']}")
        elif line is not None:
            ctx["anchor_index"][op] = i
        calls.append((st, line))
    return calls, ctx


TEXT_CHECKS = {  # shared by every case: identical source whichever case registers it first
    # a result can take as long as the backend does (JMeter, a charge): the same wait as the section check
    "visible": '''def verificar_texto_visible_flujo(driver, texto, timeout_ms=180000):
    """Verifica que el texto esté visible (espera lo que tarde el backend en responder)."""
    expect(driver.page.get_by_text(texto).first).to_be_visible(timeout=timeout_ms)
    add_step(f"El texto '{texto}' está visible.", "Exitoso")''',
    # shortcut: "in the section" = after its title in document order; enough while no later section repeats the
    # value. Waits as long as the backend may take to answer (JMeter is cut at 180 s).
    "in_section": '''def verificar_valor_en_seccion_flujo(driver, seccion, valor, timeout_ms=180000):
    """Verifica que el valor aparezca en la sección (después de su título, no en otra parte de la página)."""
    xp = f'xpath=//*[normalize-space(text())="{seccion}"]/following::*[normalize-space(text())="{valor}"]'
    expect(driver.page.locator(xp).first).to_be_visible(timeout=timeout_ms)
    add_step(f"'{valor}' aparece en '{seccion}'.", "Exitoso")''',
    "hidden": '''def verificar_texto_oculto_flujo(driver, texto):
    """Verifica que el texto esté oculto."""
    expect(driver.page.get_by_text(texto).first).to_be_hidden()
    add_step(f"El texto '{texto}' está oculto.", "Exitoso")''',
}


# A row is an element with two children: a label with no children of its own, then its value (a <span>/<span>,
# <dt>/<dd> or <th>/<td> pair). Text nodes are joined with spaces so "02" + a "Declinado" badge reads "02 Declinado".
# Called with a label: that row's value, or null. Without: every visible row.
ROWS_JS = """(only) => {
  const txt = e => { const w = document.createTreeWalker(e, NodeFilter.SHOW_TEXT), out = [];
    while (w.nextNode()) { const t = w.currentNode.nodeValue.trim(); if (t) out.push(t); } return out.join(' '); };
  const rows = [], seen = new Set();
  for (const e of document.body.querySelectorAll('*')) {
    if (e.children.length !== 2 || !e.getClientRects().length) continue;
    const [a, b] = e.children;
    if (a.children.length) continue;
    const k = txt(a), v = txt(b);
    if (!k || !v || k.length > 40 || v.length > 120 || seen.has(k)) continue;
    if (only != null) { if (k === only) return v; continue; }
    seen.add(k); rows.push({label: k, value: v});
  }
  return only != null ? null : rows;
}"""

ROW_CHECK = f'''def verificar_fila_flujo(driver, etiqueta, valor, timeout_ms=15000):
    """Verifica que la fila con esa etiqueta muestre el valor (una respuesta tarda: reintenta hasta el límite)."""
    import time
    fin, visto = time.time() + timeout_ms / 1000, None
    while True:
        visto = driver.page.evaluate({ROWS_JS!r}, etiqueta)
        if (visto is not None and valor in visto) or time.time() > fin:
            break
        time.sleep(0.5)
    assert visto is not None and valor in visto, f"La fila '{{etiqueta}}' muestra {{visto!r}}, no '{{valor}}'"
    add_step(f"La fila '{{etiqueta}}' muestra '{{valor}}'.", "Exitoso")'''

# A line that says the app is still working: the result is not there yet, whatever else stopped changing.
FAILED = r"\berror\b|fall[óo]|failed"  # an app that failed stops working on it, even with its bar part-way
BUSY = r"^(?!100(\.0+)?\s*%)\d+(\.\d+)?\s*%$|procesando|en proceso|ejecutando|cargando|conectando|processing|loading|running"

# The visible column headers of the page's tables (a table the app fills after an action names its columns here).
COLUMNS_JS = """() => [...new Set([...document.querySelectorAll('th, [role=columnheader]')]
  .filter(e => e.getClientRects().length).map(e => e.innerText.replace(/\\s+/g, ' ').trim()).filter(Boolean))]"""

# The cell under a column header, in the first row below it that has one (a table the app just filled).
# shortcut: the first row only; a page that lists older rows first needs "the last row", add it when a case needs it.
COLUMN_JS = """(label) => {
  const txt = e => { const w = document.createTreeWalker(e, NodeFilter.SHOW_TEXT), out = [];
    while (w.nextNode()) { const t = w.currentNode.nodeValue.trim(); if (t) out.push(t); } return out.join(' '); };
  for (const th of document.querySelectorAll('th, [role=columnheader]')) {
    if (txt(th) !== label || !th.getClientRects().length) continue;
    const tr = th.parentElement, i = [...tr.children].indexOf(th);
    const table = th.closest('table, [role=table], [role=grid]');
    if (!table) continue;
    const row = [...table.querySelectorAll('tr, [role=row]')].find(r => r !== tr && r.children[i] && txt(r.children[i]));
    if (row) return txt(row.children[i]);
  }
  return null;
}"""

REMEMBER = f'''def recordar_valor_flujo(driver, etiqueta, timeout_ms=240000):
    """Lee el valor que la página muestra para la etiqueta (una fila etiqueta-valor o una columna de tabla), para un paso posterior."""
    import time
    fin = time.time() + timeout_ms / 1000
    while True:  # el valor aparece cuando la app termina de procesar
        valor = driver.page.evaluate({ROWS_JS!r}, etiqueta) or driver.page.evaluate({COLUMN_JS!r}, etiqueta)
        if valor or time.time() > fin:
            break
        time.sleep(0.5)
    assert valor, f"La página no muestra '{{etiqueta}}': no hay valor que recordar"
    add_step(f"Se recordó '{{etiqueta}}': {{valor}}.", "Exitoso")
    return valor'''

OBSERVE = {
    "observar_flujo": f'''def observar_flujo(driver):
    """Lo que la página muestra ahora: sus líneas de texto y sus filas etiqueta-valor (para comparar tras el último paso)."""
    return {{"lines": driver.page.evaluate("() => document.body.innerText.split('\\\\n').map(s => s.trim()).filter(Boolean)"),
            "rows": driver.page.evaluate({ROWS_JS!r}, None), "columns": driver.page.evaluate({COLUMNS_JS!r})}}''',
    "guardar_observado_flujo": '''def guardar_observado_flujo(driver, antes, ruta, por_confirmar, despues_de, recordados=None):
    """Guarda lo que apareció tras el último paso. El resultado esperado se elige después, en el tablero: nada se afirma aquí."""
    import json, re, time
    previas = set(antes["lines"])  # una fila vieja del historial (otro proceso, otro error) no dice nada de este
    nuevas_de = lambda v: [l for l in v["lines"] if l not in previas]
    ocupada = lambda v: (any(re.search(__BUSY__, l, re.I) for l in nuevas_de(v))
                         and not any(re.search(__FAILED__, l, re.I) for l in nuevas_de(v)))
    despues, quieto, fin = observar_flujo(driver), 0, time.time() + 240
    while (quieto < 4 or ocupada(despues)) and time.time() < fin:  # espera a que la página deje de cambiar y de procesar
        time.sleep(0.5)
        ahora = observar_flujo(driver)
        quieto, despues = (quieto + 1, ahora) if ahora == despues else (0, ahora)
    vistas, nuevas = set(antes["lines"]), []
    for l in despues["lines"]:  # ni texto largo ni hexadecimal crudo: cambian en cada corrida
        if l not in vistas and len(l) <= 120 and not re.fullmatch(r"[0-9a-fA-F\\s]{12,}", l) and l not in nuevas:
            nuevas.append(l)
    filas_antes = {(r["label"], r["value"]) for r in antes["rows"]}
    filas = [r for r in despues["rows"] if (r["label"], r["value"]) not in filas_antes]  # nuevas o con otro valor
    columnas = [c for c in despues["columns"] if c not in antes["columns"]]
    from urllib.parse import urlparse
    with open(ruta, "w", encoding="utf-8") as f:
        json.dump({"page": urlparse(driver.page.url).path, "after": despues_de, "guesses": por_confirmar,
                   "lines_added": nuevas[:150], "rows_added": filas[:150], "columns_added": columnas,
                   "remembered": recordados or {}}, f, ensure_ascii=False, indent=1)
    add_step(f"Se guardaron {len(nuevas)} textos y {len(filas)} filas nuevas para elegir los resultados esperados.", "Exitoso")'''.replace("__BUSY__", repr(BUSY)).replace("__FAILED__", repr(FAILED)),
}


def build_expected(app, a, ctx):
    """-> [(expected dict, python lines or None, index of the step it follows or None for 'at the end')]"""
    out = []
    if any(e["op"] == "observe" for e in a["expected"]):
        for name, src in OBSERVE.items():
            app.flujo(name, src)
    for e in a["expected"]:
        op, g, line = e["op"], e["g"], None
        if op == "observe":  # rendered once, around the last step (render_test)
            continue
        if op == "row_value":
            n = app.flujo("verificar_fila_flujo", ROW_CHECK)
            line = f"co.{n}(driver, {g[0]!r}, {value_expr(g[1], a['remembered'])})"
        elif op in ("text_visible", "text_hidden"):
            kind = "visible" if op == "text_visible" else "hidden"
            n = app.flujo(f"verificar_texto_{'visible' if kind == 'visible' else 'oculto'}_flujo", TEXT_CHECKS[kind])
            line = f"co.{n}(driver, {value_expr(g[0], a['remembered'])})"
        elif op == "state_before_after":  # two checks at two moments: before any input, and right before clicking it
            before, after = ctx["first_input"], ctx["click_index"].get(g[0])
            if before and after != 0:  # both need a step before them to anchor to (index 0 has none)
                out.append((e, f"co.{state_flujo(app, g[0], g[1], ctx['page'])}(driver)", before - 1))
                # never clicked in this case: "after" is the end of the test
                out.append((e, f"co.{state_flujo(app, g[0], g[2], ctx['page'])}(driver)", None if after is None else after - 1))
                continue
        elif op == "field_value":  # the input holds what the case typed into it (matched by the field's name in the steps)
            fills = [st for st in a["steps"] if st["op"] in ("fill", "select") and st.get("loc")]
            hit = next((st for st in fills if st["g"][0].lower() in g[0].lower() or g[0].lower() in st["g"][0].lower()),
                       fills[-1] if fills else None)
            if hit:
                loc = hit["loc"]
                if hit["op"] == "fill":  # a text input: its value is the typed text
                    body = f"""    expect(driver.page.locator(L.{loc})).to_have_value(valor)
    add_step("El campo tiene el valor escrito.", "Exitoso")"""
                else:  # a dropdown: the option it shows (a native <select> or a custom combobox)
                    body = f"""    mostrado = driver.page.locator(L.{loc}).evaluate("e => e.tagName === 'SELECT' ? e.options[e.selectedIndex].text : e.innerText")
    assert valor in mostrado, f"El campo muestra '{{mostrado}}', no '{{valor}}'"
    add_step("El campo muestra la opción elegida.", "Exitoso")"""
                n = app.flujo(f"verificar_valor_{loc.lower()}_flujo", f'''def verificar_valor_{loc.lower()}_flujo(driver, valor):
    """Verifica que el campo muestre el valor que se escribió o eligió."""
{body}''')
                line = f"co.{n}(driver, {hit['col']})"
        elif op == "order_in_section" and a["data"]:  # the value looked for: the first thing the case typed or picked
            n = app.flujo("verificar_valor_en_seccion_flujo", TEXT_CHECKS["in_section"])
            line = f"co.{n}(driver, {g[0]!r}, {next(iter(a['data']))})"
        elif op == "numbers_visible":
            nums = re.findall(r"\b\d{6,}\b", e["text"])
            results = app.sections.get("results") if re.search(r"results table|tabla de resultados", e["text"], re.I) else None
            if results and nums:  # "in the results table": only after the results section's title, never the example table
                n = app.flujo("verificar_valor_en_seccion_flujo", TEXT_CHECKS["in_section"])
                line = "\n    ".join(f"co.{n}(driver, {results!r}, {x!r})" for x in nums)
            else:
                n = app.flujo("verificar_texto_visible_flujo", TEXT_CHECKS["visible"])
                line = "\n    ".join(f"co.{n}(driver, {x!r})" for x in nums) if nums else None
        elif op == "download_ok" and ctx["has_download"]:
            line = 'assert archivo_descargado and os.path.exists(archivo_descargado), "La descarga no generó un archivo."'
        elif op == "rejected_client":
            line = f"co.{state_flujo(app, g[0], g[1], ctx['page'])}(driver)"
            if ctx["has_mock"]:
                line += '\n    assert mock.count == 0, "Se envió una petición aunque el archivo debía rechazarse en el cliente."'
        elif op == "max_posts" and ctx["has_mock"]:
            n = 1 if g[0] == "one" else int(g[0])
            line = (f'assert mock.count <= {n}, f"Se enviaron {{mock.count}} peticiones POST (máximo {n}): '
                    f'posible doble cobro."')
        elif op == "error_shown":
            app.loc("MENSAJE_ERROR", "role=alert", "confirmar el selector del aviso o toast de error")
            n = app.flujo("verificar_mensaje_de_error_flujo", '''def verificar_mensaje_de_error_flujo(driver):
    """Verifica que se muestre un aviso de error al usuario."""
    expect(driver.page.locator(L.MENSAJE_ERROR).first).to_be_visible()
    add_step("Se muestra un aviso de error al usuario.", "Exitoso")''')
            line = f"co.{n}(driver)"
        elif op == "button_ready" and ctx["last_button"]:
            app.loc("SPINNER", "role=progressbar", "confirmar el selector del indicador de carga")
            m = app.flujo("verificar_sin_spinner_flujo", '''def verificar_sin_spinner_flujo(driver):
    """Verifica que no quede un indicador de carga atascado."""
    expect(driver.page.locator(L.SPINNER).first).to_be_hidden()
    add_step("No hay indicador de carga atascado.", "Exitoso")''')
            line = f"co.{state_flujo(app, ctx['last_button'], g[0], ctx['page'])}(driver)\n    co.{m}(driver)"  # g[0]: enabled | disabled, as the case says
        anchor = ctx["anchor_index"].get(ANCHORS.get(op)) if op in ANCHORS else None
        out.append((e, line, anchor))
    return out


# ---- rendering ---------------------------------------------------------------------------------
def render_locators(app_name, app):
    rows = [f"# apps/{app_name}/locators/{app_slug(app_name)}_locators.py",
            "#", "# Generado por HydraLabs. Los selectores son CANDIDATOS derivados de los textos del caso",
            "# (role + nombre accesible); los marcados TODO son suposiciones: confirmar con Codegen o el DOM real.", "",
            "", f"class {app_name}Locators:"]
    for name, (value, todo) in app.locators.items():
        if name in app.confirmed:  # verified on the real app: replaces the guess and drops its TODO
            rows.append(f"    {name} = {app.confirmed[name]!r}  # confirmado en el portal real")
        else:
            rows.append(f"    {name} = {value!r}" + (f"  # TODO: {todo}" if todo else ""))
    if not app.locators:  # a case that only navigates and reads text has no selectors; an empty class is a SyntaxError
        rows.append("    pass")
    return "\n".join(rows) + "\n"


def render_module(app_name, app):
    head = f'''# apps/{app_name}/modules/{app_slug(app_name)}_module.py
#
# Generado por HydraLabs: un flujo reutilizable por acción distinta de los casos.

import os
from playwright.sync_api import expect
from utils.driver_wrapper import DriverWrapper
from utils.network_mock import RequestMock
from utils.test_files import binary_payload, csv_payload
from apps.{app_name}.locators.{app_slug(app_name)}_locators import {app_name}Locators as L
from config.settings import Config
from utils.templete_report import add_step
'''
    return head + "\n\n" + "\n\n\n".join(app.flujos.values()) + "\n"


# a case that starts signed out: the app's sign-in (when it has one) is skipped for it
SIGNED_OUT = re.compile(r"\b(signed|logged) out\b|\b(not|nobody|no one|no user)\b.*\b(signed|logged) in\b|\bsin (iniciar )?sesi[oó]n\b|\bsesi[oó]n cerrada\b", re.I)


def render_test(case, a, calls, ctx, expected, app_name):
    token, key = a["token"], case["id"]
    title = re.sub(r"^TC-\d+\s*[–-]\s*", "", plain(case["name"]))
    fn = f"test_{token}_{slug(title)[:48]}"
    cols = list(a["data"])
    L = ["# tests/%s/test_%s.py" % (app_name, token), "#", f"# {key} - {plain(case['name'])}",
         "# Generado por HydraLabs desde Jira. Pasos pendientes: " + (str(len(a["pending"])) if a["pending"] else "ninguno"), "",
         "import os", "import pytest", "",
         f"from apps.{app_name}.modules import {app_slug(app_name)}_module as co",
         "from utils.csv_reader import cargar_datos_csv", "from config.settings import Config",
         "from utils.templete_report import set_business_mode, add_step", "",
         "ROOT_DIR = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))"]
    if cols:
        L += [f'CASO_CSV = os.path.join(ROOT_DIR, "apps", "{app_name}", "data", "{token}_data.csv")',
              "DATA_CASO = cargar_datos_csv(CASO_CSV)"]
    L += ["", f"CASO_ID = {key!r}"]
    if cols:
        L += ["datos_caso = next((fila for fila in DATA_CASO if fila[0] == CASO_ID), None)"]
    if ctx["has_download"]:
        L += ['DOWNLOADS_DIR = os.path.join(ROOT_DIR, "reports", "downloads")']
    L += ["", ""]
    if SIGNED_OUT.search(plain(case.get("precondition", ""))):
        L.append("@pytest.mark.signed_out")
    L.append(f"def {fn}(driver):")
    if a["pending"]:
        L.append(f"    pytest.skip({('Pasos sin automatizar: ' + ' | '.join(a['pending']))!r})")
    if cols:
        L += ["    if not datos_caso:", '        pytest.skip(f"No se encontraron datos para el caso {CASO_ID} en el CSV.")',
              f"    _caso_id, {', '.join(cols)} = datos_caso" if len(cols) > 1 else f"    _caso_id, {cols[0]} = datos_caso"]
    L += ["", "    set_business_mode(True)", ""]
    if plain(case.get("precondition", "")):
        L += ["    # ----- Precondición -----", f"    add_step({('Precondición: ' + plain(case['precondition']))!r}, level=\"business\")"]
    if ctx["pre_line"]:
        L.append(f"    {ctx['pre_line']}")
    by_anchor = {}
    for e, line, anchor in expected:
        if anchor is not None:
            by_anchor.setdefault(anchor, []).append((e, line))
    guesses = [TO_CONFIRM.sub("", e["text"]) for e in a["expected"] if e["op"] == "observe"]
    if guesses and not calls:
        L.append('    antes = {"lines": [], "rows": [], "columns": []}')
    for i, (st, line) in enumerate(calls):
        if guesses and i == len(calls) - 1:  # what the page shows right before the last step, to see what it adds
            L.append("    antes = co.observar_flujo(driver)")
        L += ["", f"    # ----- Paso {st['n']}: {st['text']} -----", f"    add_step({st['text']!r}, level=\"business\")"]
        L.append(f"    {line}" if line else "    # PENDIENTE: sin regla para este paso")
        for e, eline in by_anchor.get(i, []):  # an expected result that is true right after this step
            L.append(f"    add_step({('Esperado: ' + e['text'])!r}, level=\"business\")")
            L.append(f"    {eline}")
    if guesses:
        L += ["", "    # ----- Resultados por confirmar: se guarda lo que apareció -----",
              f"    co.guardar_observado_flujo(driver, antes, os.path.join(ROOT_DIR, 'observed.json'), {guesses!r}, "
              f"{(calls[-1][0]['text'] if calls else '')!r}, "
              "{" + ", ".join(f"{n!r}: {remembered_var(n)}" for n in sorted(a["remembered"])) + "})"]
    rest = [(e, line) for e, line, anchor in expected if anchor is None]
    if rest:
        L += ["", "    # ----- Resultados esperados -----"]
    for e, line in rest:
        L.append(f"    add_step({('Esperado: ' + e['text'])!r}, level=\"business\")")
        L.append(f"    {line}" if line else "    # PENDIENTE: resultado esperado sin aserción automática")
    L += ["", "    driver.delete_all_cookies()", ""]
    return "\n".join(L)


def write(path, text):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8", newline="\n") as f:
        f.write(text)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--cases", required=True, help="directory with *.case.json (cmd output of the Jira workflow)")
    ap.add_argument("--include-review", action="store_true", help="also read <cases>/review")
    ap.add_argument("--only", default="", help="render just these case ids (comma-separated); the other cases in --cases still supply the default values")
    ap.add_argument("--app", required=True, help="app folder name, e.g. CobroOrdenes")
    ap.add_argument("--out", required=True)
    a = ap.parse_args()

    files = sorted(glob.glob(os.path.join(a.cases, "*.case.json")))
    if a.include_review:
        files += sorted(glob.glob(os.path.join(a.cases, "review", "*.case.json")))
    cases = sorted((json.load(open(f, encoding="utf-8")) for f in files), key=lambda c: c["id"])

    analyses = [analyse(c) for c in cases]
    defaults = {}  # first value seen for each captured field: a valid row for steps that need one (e.g. junk CSVs)
    for an in analyses:
        for k, v in an["data"].items():
            defaults.setdefault(k, v)

    if a.only:  # defaults above came from every case; from here on only the requested ones are written
        wanted = set(a.only.split(","))  # a playlist renders its whole flow into one folder: one shared locators file
        keep = [i for i, c in enumerate(cases) if c["id"] in wanted]
        cases, analyses = [cases[i] for i in keep], [analyses[i] for i in keep]
    app_dir, tests_dir = os.path.join(a.out, "apps", a.app), os.path.join(a.out, "tests", a.app)
    confirmed_path = os.path.join(app_dir, "locators.confirmed.json")
    confirmed = json.load(open(confirmed_path, encoding="utf-8")) if os.path.exists(confirmed_path) else None
    app, report, expected_rows = App(confirmed), [], []
    for case, an in zip(cases, analyses):
        calls, ctx = build_calls(app, an, defaults)
        exp = build_expected(app, an, ctx)
        write(os.path.join(tests_dir, f"test_{an['token']}.py"), render_test(case, an, calls, ctx, exp, a.app))
        if an["data"]:
            buf = io.StringIO()  # quoted: an option like "Plan 08 (Compra Normal, Dptal SBIA, con CVV)" has commas
            csv.writer(buf, lineterminator="\n").writerows([["caso_id", *an["data"]], [case["id"], *an["data"].values()]])
            write(os.path.join(app_dir, "data", f"{an['token']}_data.csv"), buf.getvalue())
        expected_rows.append((case["id"], " ".join(e["text"] for e in an["expected"])))
        # per step, what it was mapped to: the locator in force (confirmed on the real app, or still a guess)
        # "column": the data CSV column this step reads (fill/select), so a person can see which step a value is for
        step_map = [{"n": s["n"], "text": s["text"], "mapped": bool(s["op"]), "locator": app.located(s.get("loc"))[0],
                     "confirmed": app.located(s.get("loc"))[1], "column": s["col"]}
                    for s, _ in calls]
        report.append({"case": case["id"], "map": step_map, "steps_mapped": sum(1 for s, _ in calls if s["op"]), "steps": len(calls),
                       "expected_asserted": len({id(e) for e, l, _ in exp if l}), "expected": len(an["expected"]),
                       "pending": an["pending"]})

    write(os.path.join(app_dir, "locators", f"{app_slug(a.app)}_locators.py"), render_locators(a.app, app))
    write(os.path.join(app_dir, "modules", f"{app_slug(a.app)}_module.py"), render_module(a.app, app))
    for sub in ("locators", "modules"):
        init = os.path.join(app_dir, sub, "__init__.py")
        if not os.path.exists(init):
            write(init, "")
    support = os.path.join(os.path.dirname(os.path.abspath(__file__)), "support")
    for name in ("test_files.py", "network_mock.py"):  # new generic utils; never overwrites anything else
        os.makedirs(os.path.join(a.out, "utils"), exist_ok=True)
        shutil.copyfile(os.path.join(support, name), os.path.join(a.out, "utils", name))
    os.makedirs(os.path.join(app_dir, "data"), exist_ok=True)  # a case with no CSV fields never created it
    with open(os.path.join(app_dir, "data", "expected_result.csv"), "w", encoding="utf-8", newline="") as f:
        w = csv.writer(f)
        w.writerow(["test_id", "expected_result"])
        w.writerows(expected_rows)
    print(json.dumps(report, indent=2, ensure_ascii=False))


if __name__ == "__main__":
    main()
