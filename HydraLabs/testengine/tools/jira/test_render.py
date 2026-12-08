"""Renders the three DWQ cases to README-format pytest files, then EXECUTES the generated tests against a fake
browser with just enough of the real framework stubbed (same call shapes as utils/driver_wrapper.py)."""
import csv, importlib, importlib.util, json, os, subprocess, sys, tempfile, textwrap, unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import jira2case  # noqa: E402

STUBS = {
    "config/__init__.py": "",
    "config/settings.py": "class Config:\n    BASE_URL = 'https://portal.test/'\n    PLAYWRIGHT_TIMEOUT = 5\n",
    "utils/__init__.py": "",
    "utils/templete_report.py": "STEPS = []\ndef set_business_mode(v): pass\ndef add_step(msg, status=None, level=None): STEPS.append(msg)\n",
    "utils/csv_reader.py": ("import csv\ndef cargar_datos_csv(path):\n"
                           "    with open(path, newline='', encoding='utf-8') as f:\n        return [tuple(r) for r in list(csv.reader(f))[1:]]\n"),
    "utils/driver_wrapper.py": textwrap.dedent("""
        class DriverWrapper:
            def __init__(self, driver): self.driver, self.page = driver, driver.page
            def click(self, selector, description=None): self.page.click(selector)
            def send_keys(self, selector, text, description=None, is_secret=False): self.page.fill(selector, text)
        """),
    "playwright/__init__.py": "",
    "playwright/sync_api.py": "from unittest.mock import MagicMock\nexpect = MagicMock()\n",
}


def case_from_fixture(key):
    with open(os.path.join(HERE, "fixtures", "rendered", key + ".html"), encoding="utf-8") as f:
        html = f.read()
    return jira2case.convert(html, key, f"{key} case", "en", "DWQ-129", "Medium")


class OnlyTest(unittest.TestCase):
    """DWQ-132's junk.csv step can only be mapped with default values that other cases (DWQ-130) supply. Rendering one
    case at a time (the router does) must still see them, or a deterministic step gets sent to the model."""

    def render(self, cases, only=None):
        with tempfile.TemporaryDirectory() as d:
            for k in cases:
                with open(os.path.join(d, k + ".case.json"), "w", encoding="utf-8") as f:
                    json.dump(case_from_fixture(k), f)
            out = os.path.join(d, "out")
            cmd = [sys.executable, os.path.join(HERE, "render_pytest.py"), "--cases", d, "--app", "App", "--out", out]
            r = subprocess.run(cmd + (["--only", only] if only else []), capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stderr)
            return json.loads(r.stdout), sorted(os.listdir(os.path.join(out, "tests", "App")))

    def test_only_renders_one_case_but_keeps_the_defaults_from_the_others(self):
        report, files = self.render(["DWQ-130", "DWQ-132"], only="DWQ-132")
        self.assertEqual(files, ["test_dwq_132.py"])
        self.assertEqual([r["case"] for r in report], ["DWQ-132"])
        self.assertEqual(report[0]["pending"], [])

    def test_alone_without_siblings_the_step_stays_pending(self):  # documents WHY the router passes every stored case
        report, _ = self.render(["DWQ-132"])
        self.assertTrue(report[0]["pending"])


class ButtonStateTest(unittest.TestCase):
    """DWQ-132's last expected result said the button returns to ENABLED; the portal clears the file after a failed upload, so
    it is DISABLED until the user adds something again. Both wordings must map (the author decides which is right)."""

    def render_with(self, text):
        case = case_from_fixture("DWQ-132")
        case["expected"][3]["text"] = text
        with tempfile.TemporaryDirectory() as d:
            for k, c in (("DWQ-130", case_from_fixture("DWQ-130")), ("DWQ-132", case)):
                with open(os.path.join(d, k + ".case.json"), "w", encoding="utf-8") as f:
                    json.dump(c, f)
            out = os.path.join(d, "out")
            r = subprocess.run([sys.executable, os.path.join(HERE, "render_pytest.py"), "--cases", d, "--only", "DWQ-132", "--app", "App", "--out", out],
                               capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stderr)
            return json.loads(r.stdout)[0], open(os.path.join(out, "tests", "App", "test_dwq_132.py"), encoding="utf-8").read()

    def test_enabled_wording_still_maps_to_enabled(self):
        rep, test = self.render_with("The button returns to the enabled state with no stuck spinner.")
        self.assertEqual(rep["pending"], [])
        self.assertIn("verificar_subir_y_procesar_en_cobro_ordenes_enabled_flujo", test)

    def test_disabled_wording_maps_to_disabled(self):
        rep, test = self.render_with("The button returns to the disabled state with no stuck spinner.")
        self.assertEqual(rep["pending"], [])
        self.assertIn("verificar_subir_y_procesar_en_cobro_ordenes_disabled_flujo", test)
        self.assertNotIn("verificar_subir_y_procesar_en_cobro_ordenes_enabled_flujo", test.split("def test_")[1])  # the check itself changed


class AppSlugTest(unittest.TestCase):
    def test_matches_the_go_side(self):  # Go names the files it reads back; a mismatch loses the locators file
        import render_pytest
        self.assertEqual([render_pytest.app_slug(a) for a in ("CobroOrdenes", "PortalQA", "Toolshop", "QAPortal2Go")],
                         ["cobro_ordenes", "portal_qa", "toolshop", "qaportal2_go"])


class TypedValueTest(unittest.TestCase):
    def test_a_backticked_value_with_spaces_stays_whole(self):  # not field "Mensaje Solicitud ... (Compra", option "Banda)"
        import render_pytest
        case = {"id": "SPDH-1", "steps": [
            {"n": "1", "action": "Select Mensaje `Solicitud de Plan 08 (Compra Seteo NIP Banda)`."},
            {"n": "2", "action": "Select Tipo_Mensaje (EBCDIC, 2 hex) `0`."},
            {"n": "3", "action": "Enter Referencia `ABC 123`."},
            {"n": "4", "action": "Enter order number 98."}], "expected": []}
        steps = render_pytest.analyse(case)["steps"]
        self.assertEqual([(st["op"], st["g"]) for st in steps], [
            ("select", ("Mensaje", "Solicitud de Plan 08 (Compra Seteo NIP Banda)")),
            ("select", ("Tipo_Mensaje (EBCDIC, 2 hex)", "0")),
            ("fill", ("Referencia", "ABC 123")),
            ("fill", ("order number", "98"))])


class ToConfirmTest(unittest.TestCase):
    def test_a_result_to_confirm_records_what_appears_and_asserts_nothing(self):
        case = {"id": "SPDH-9", "name": "Send", "language": "en", "precondition": "",
                "steps": [{"n": "1", "action": "Navigate to `/SPDH`."}, {"n": "2", "action": 'Click "Enviar".'}],
                "expected": [{"text": '(to confirm) The page shows "respuesta del switch".'}]}
        with tempfile.TemporaryDirectory() as d:
            os.makedirs(os.path.join(d, "cases"))
            with open(os.path.join(d, "cases", "SPDH-9.case.json"), "w") as f:
                json.dump(case, f)
            subprocess.check_output([sys.executable, os.path.join(HERE, "render_pytest.py"), "--cases", os.path.join(d, "cases"), "--app", "App", "--out", d])
            body = open(os.path.join(d, "tests", "App", "test_spdh_9.py"), encoding="utf-8").read().split("def test_")[1]
        self.assertLess(body.index("antes = co.observar_flujo(driver)"), body.index("hacer_clic_enviar"))  # before the last step
        self.assertIn("guardar_observado_flujo(driver, antes", body)
        self.assertNotIn("verificar_texto_visible", body)  # a guess is never asserted
        self.assertNotIn("PENDIENTE", body)


class RowValueTest(unittest.TestCase):
    def test_a_row_sentence_checks_that_row_and_the_module_compiles(self):
        case = {"id": "SPDH-9", "name": "Send", "language": "en", "precondition": "",
                "steps": [{"n": "1", "action": "Navigate to `/SPDH`."}, {"n": "2", "action": 'Click "Enviar".'}],
                "expected": [{"text": 'The "Codigo_Respuesta" row shows "02 Declinado".'}, {"text": '(to confirm) The page shows "x".'}]}
        with tempfile.TemporaryDirectory() as d:
            os.makedirs(os.path.join(d, "cases"))
            with open(os.path.join(d, "cases", "SPDH-9.case.json"), "w") as f:
                json.dump(case, f)
            report = json.loads(subprocess.check_output([sys.executable, os.path.join(HERE, "render_pytest.py"), "--cases", os.path.join(d, "cases"), "--app", "App", "--out", d]))
            body = open(os.path.join(d, "tests", "App", "test_spdh_9.py"), encoding="utf-8").read()
            mods = [os.path.join(r, f) for r, _, fs in os.walk(d) for f in fs if f.endswith("_module.py")]
            for m in mods:
                compile(open(m, encoding="utf-8").read(), m, "exec")
        self.assertIn("verificar_fila_flujo(driver, 'Codigo_Respuesta', '02 Declinado')", body)
        self.assertIn("'Click \"Enviar\".', {})", body)  # the observed state is filed under the last step
        self.assertEqual(report[0]["expected_asserted"], 1)
        self.assertTrue(mods)

    def test_rows_are_read_like_the_spdh_panel(self):
        import importlib.util
        if importlib.util.find_spec("playwright") is None:
            self.skipTest("playwright not installed")
        html = """<label>Mensaje</label><input>
          <div><span>Codigo_Respuesta</span><span>02<span class=badge>Declinado</span></span></div>
          <div><span>Monto</span><span>00000000</span></div>
          <div><span>Info_Gral_Usuario</span><div><div><span>a</span><span>b</span></div></div><i></i></div>
          <div style="display:none"><span>Hidden</span><span>1</span></div>"""
        # its own process: other tests here stand a fake playwright in sys.modules
        script = ("import json, sys\nsys.path.insert(0, %r)\nfrom render_pytest import ROWS_JS\n"
                  "from playwright.sync_api import sync_playwright\nwith sync_playwright() as p:\n"
                  "    b = p.chromium.launch(); page = b.new_page(); page.set_content(%r)\n"
                  "    print(json.dumps([page.evaluate(ROWS_JS, None), page.evaluate(ROWS_JS, 'Codigo_Respuesta')])); b.close()\n") % (HERE, html)
        rows, one = json.loads(subprocess.check_output([sys.executable, "-c", script]))
        self.assertIn({"label": "Codigo_Respuesta", "value": "02 Declinado"}, rows)
        self.assertIn({"label": "Monto", "value": "00000000"}, rows)
        self.assertNotIn("Hidden", [r["label"] for r in rows])
        self.assertNotIn("Info_Gral_Usuario", [r["label"] for r in rows])
        self.assertEqual(one, "02 Declinado")


class RememberTest(unittest.TestCase):
    def test_a_value_made_on_one_page_is_typed_on_the_next(self):
        case = {"id": "PQA-20", "name": "Create then charge", "language": "en", "precondition": "",
                "steps": [{"n": "1", "action": "Navigate to `/Generacion_Ordenes_BT`."}, {"n": "2", "action": 'Click "Generar".'},
                          {"n": "3", "action": 'Remember "Orden #" as [ORDER].'}, {"n": "4", "action": "Navigate to `/cobro_ordenes`."},
                          {"n": "5", "action": "Enter número de orden `[ORDER]`."}, {"n": "6", "action": 'Click "Procesar".'}],
                "expected": [{"text": 'The page shows "[ORDER]".'}]}
        with tempfile.TemporaryDirectory() as d:
            os.makedirs(os.path.join(d, "cases"))
            with open(os.path.join(d, "cases", "PQA-20.case.json"), "w") as f:
                json.dump(case, f)
            report = json.loads(subprocess.check_output([sys.executable, os.path.join(HERE, "render_pytest.py"), "--cases", os.path.join(d, "cases"), "--app", "App", "--out", d]))
            body = open(os.path.join(d, "tests", "App", "test_pqa_20.py"), encoding="utf-8").read().split("def test_")[1]
            csvs = [os.path.join(r, f) for r, _, fs in os.walk(d) for f in fs if f.endswith("_data.csv")]
            csv = open(csvs[0], encoding="utf-8").read() if csvs else ""
        self.assertEqual(report[0]["pending"], [])
        self.assertIn("recordado_order = co.recordar_valor_flujo(driver, 'Orden #')", body)
        self.assertIn("(driver, recordado_order)", body.split("Paso 5")[1].split("Paso 6")[0])  # typed from the page, not .env
        self.assertIn("verificar_texto_visible_flujo(driver, recordado_order)", body)
        self.assertNotIn("ENV:ORDER", csv)
        self.assertLess(body.index("recordar_valor_flujo"), body.index("navegar_a_cobro_ordenes"))

    def test_a_first_run_records_what_it_remembered(self):
        case = {"id": "PQA-21", "name": "Create then charge", "language": "en", "precondition": "",
                "steps": [{"n": "1", "action": "Navigate to `/Generacion_Ordenes_BT`."}, {"n": "2", "action": 'Remember "Orden Generada" as [ORDER].'},
                          {"n": "3", "action": 'Click "Procesar".'}],
                "expected": [{"text": '(to confirm) The page shows "x".'}]}
        with tempfile.TemporaryDirectory() as d:
            os.makedirs(os.path.join(d, "cases"))
            with open(os.path.join(d, "cases", "PQA-21.case.json"), "w") as f:
                json.dump(case, f)
            subprocess.check_output([sys.executable, os.path.join(HERE, "render_pytest.py"), "--cases", os.path.join(d, "cases"), "--app", "App", "--out", d])
            body = open(os.path.join(d, "tests", "App", "test_pqa_21.py"), encoding="utf-8").read()
        self.assertIn("{'ORDER': recordado_order})", body)


    def test_the_column_reader_finds_the_new_order(self):
        import importlib.util
        if importlib.util.find_spec("playwright") is None:
            self.skipTest("playwright not installed")
        html = """<table><thead><tr><th></th><th>Orden #</th><th>Orden Generada</th><th>Tienda</th></tr></thead>
          <tbody><tr><td>+</td><td>9800074297</td><td>Sí</td><td>0001</td></tr></tbody></table>
          <div><span>Folio</span><span>F-12</span></div>"""
        script = ("import json, sys\nsys.path.insert(0, %r)\nfrom render_pytest import COLUMN_JS, ROWS_JS\n"
                  "from playwright.sync_api import sync_playwright\nwith sync_playwright() as p:\n"
                  "    b = p.chromium.launch(); page = b.new_page(); page.set_content(%r)\n"
                  "    print(json.dumps([page.evaluate(COLUMN_JS, 'Orden #'), page.evaluate(COLUMN_JS, 'Nada'), page.evaluate(ROWS_JS, 'Folio')])); b.close()\n") % (HERE, html)
        self.assertEqual(json.loads(subprocess.check_output([sys.executable, "-c", script])), ["9800074297", None, "F-12"])


class StateAfterWithoutClickTest(unittest.TestCase):
    """"X is disabled before ... and enabled after" when the case never clicks X: the "after" check ends the test."""

    def test_after_is_checked_at_the_end(self):
        case = {"id": "DEMO-1", "name": "TC-1 - Add only", "language": "en", "precondition": "",
                "steps": [{"n": "1", "action": "Navigate to `/cobro_ordenes`."}, {"n": "2", "action": "Enter order number `98`."},
                          {"n": "3", "action": 'Click "Agregar".'}],
                "expected": [{"text": '"Procesar" is disabled before the order is added and enabled after.'}]}
        with tempfile.TemporaryDirectory() as d:
            os.makedirs(os.path.join(d, "cases"))
            with open(os.path.join(d, "cases", "DEMO-1.case.json"), "w") as f:
                json.dump(case, f)
            report = json.loads(subprocess.check_output([sys.executable, os.path.join(HERE, "render_pytest.py"),
                                                         "--cases", os.path.join(d, "cases"), "--app", "App", "--out", d]))
            test = open(os.path.join(d, "tests", "App", "test_demo_1.py"), encoding="utf-8").read()
        self.assertEqual((report[0]["expected_asserted"], report[0]["expected"]), (1, 1))
        body = test.split("def test_")[1]
        self.assertLess(body.index("verificar_procesar_en_cobro_ordenes_disabled_flujo"), body.index("capturar_order_number_en_cobro_ordenes_flujo"))
        self.assertGreater(body.index("verificar_procesar_en_cobro_ordenes_enabled_flujo"), body.index("hacer_clic_agregar_en_cobro_ordenes_flujo"))


class NoLocatorsTest(unittest.TestCase):
    def test_a_case_with_nothing_to_click_still_imports(self):
        case = {"id": "DEMO-1", "name": "TC-1 - Title", "language": "en", "precondition": "",
                "steps": [{"n": "1", "action": "Navigate to `/orders`."}], "expected": []}
        with tempfile.TemporaryDirectory() as d:
            os.makedirs(os.path.join(d, "cases"))
            with open(os.path.join(d, "cases", "DEMO-1.case.json"), "w") as f:
                json.dump(case, f)
            subprocess.check_output([sys.executable, os.path.join(HERE, "render_pytest.py"), "--cases", os.path.join(d, "cases"), "--app", "App", "--out", d])
            src = open(os.path.join(d, "apps", "App", "locators", "app_locators.py"), encoding="utf-8").read()
        compile(src, "app_locators.py", "exec")  # an empty class body is a SyntaxError


class PerPageLocatorsTest(unittest.TestCase):
    """The same button text on two pages is two locators and two functions; a case that never navigates keeps plain names."""

    def test_two_pages_two_enviar(self):
        cases = {"DEMO-1": ["Navigate to `/SPDH`.", 'Click "Enviar".'], "DEMO-2": ["Navigate to `/ordenes`.", 'Click "Enviar".'],
                 "DEMO-3": ['Click "Enviar".']}
        with tempfile.TemporaryDirectory() as d:
            os.makedirs(os.path.join(d, "cases"))
            for k, steps in cases.items():
                with open(os.path.join(d, "cases", k + ".case.json"), "w") as f:
                    json.dump({"id": k, "name": "TC", "language": "en", "precondition": "", "expected": [],
                               "steps": [{"n": str(i + 1), "action": a} for i, a in enumerate(steps)]}, f)
            subprocess.check_output([sys.executable, os.path.join(HERE, "render_pytest.py"), "--cases", os.path.join(d, "cases"), "--app", "App", "--out", d])
            loc = open(os.path.join(d, "apps", "App", "locators", "app_locators.py"), encoding="utf-8").read()
            mod = open(os.path.join(d, "apps", "App", "modules", "app_module.py"), encoding="utf-8").read()
        for name in ("SPDH__BOTON_ENVIAR", "ORDENES__BOTON_ENVIAR", "    BOTON_ENVIAR"):
            self.assertIn(name, loc)
        self.assertIn("L.SPDH__BOTON_ENVIAR", mod.split("def hacer_clic_enviar_en_spdh_flujo")[1].split("def ")[0])
        self.assertIn("L.ORDENES__BOTON_ENVIAR", mod.split("def hacer_clic_enviar_en_ordenes_flujo")[1].split("def ")[0])


class QuotedSelectTest(unittest.TestCase):
    """Select "a value, with spaces" in "Field": two picks in one field are two values; commas survive the CSV."""

    def test_two_picks_in_one_dropdown(self):
        steps = ["Navigate to `/SPDH`.", 'Select "Greet" in "Mensaje".', 'Click "Enviar".',
                 'Select "Solicitud de Plan 08 (Compra Normal, Dptal SBIA)" in "Mensaje".', 'Click "Enviar".']
        with tempfile.TemporaryDirectory() as d:
            os.makedirs(os.path.join(d, "cases"))
            with open(os.path.join(d, "cases", "DEMO-1.case.json"), "w") as f:
                json.dump({"id": "DEMO-1", "name": "TC", "language": "en", "precondition": "", "expected": [],
                           "steps": [{"n": str(i + 1), "action": a} for i, a in enumerate(steps)]}, f)
            rep = json.loads(subprocess.check_output([sys.executable, os.path.join(HERE, "render_pytest.py"), "--cases",
                                                      os.path.join(d, "cases"), "--app", "App", "--out", d]))[0]
            rows = list(csv.reader(open(os.path.join(d, "apps", "App", "data", "demo_1_data.csv"), encoding="utf-8")))
            test = open(os.path.join(d, "tests", "App", "test_demo_1.py"), encoding="utf-8").read()
        self.assertEqual(rep["pending"], [])
        self.assertEqual(rows, [["caso_id", "mensaje", "mensaje_2"], ["DEMO-1", "Greet", "Solicitud de Plan 08 (Compra Normal, Dptal SBIA)"]])
        self.assertIn("co.seleccionar_mensaje_en_spdh_flujo(driver, mensaje)", test)
        self.assertIn("co.seleccionar_mensaje_en_spdh_flujo(driver, mensaje_2)", test)
        self.assertEqual([m["column"] for m in rep["map"]], [None, "mensaje", None, "mensaje_2", None])


class SignedOutTest(unittest.TestCase):
    """A case whose precondition says nobody is signed in skips the app's sign-in; every other case keeps it."""

    def render(self, precondition):
        case = {"id": "DEMO-1", "name": "TC-1 - Open", "language": "en", "precondition": precondition,
                "steps": [{"n": "1", "action": "Navigate to `/login`."}], "expected": []}
        with tempfile.TemporaryDirectory() as d:
            os.makedirs(os.path.join(d, "cases"))
            with open(os.path.join(d, "cases", "DEMO-1.case.json"), "w") as f:
                json.dump(case, f)
            subprocess.check_output([sys.executable, os.path.join(HERE, "render_pytest.py"), "--cases", os.path.join(d, "cases"), "--app", "App", "--out", d])
            return open(os.path.join(d, "tests", "App", "test_demo_1.py"), encoding="utf-8").read()

    def test_marker(self):
        for pre in ("Nobody is signed in.", "The user is logged out.", "Sin iniciar sesión.", "No user is logged in yet."):
            self.assertIn("@pytest.mark.signed_out\ndef test_", self.render(pre), pre)
        for pre in ("The QA user is signed in.", "", "Orders exist."):
            self.assertNotIn("signed_out", self.render(pre), pre)


class RenderTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.TemporaryDirectory()
        root = cls.tmp.name
        cases = os.path.join(root, "cases")
        os.makedirs(cases)
        for key in ("DWQ-130", "DWQ-131", "DWQ-132"):
            c = case_from_fixture(key)
            c["name"] = {"DWQ-130": "TC-1 – Manual order entry (Happy Path)", "DWQ-131": "TC-2 – Bulk CSV upload (Happy Path)",
                         "DWQ-132": "TC-3 – Invalid input (Negative)"}[key]
            with open(os.path.join(cases, key + ".case.json"), "w", encoding="utf-8") as f:
                json.dump(c, f)
        cls.out = os.path.join(root, "out")
        cls.report = json.loads(subprocess.check_output(
            [sys.executable, os.path.join(HERE, "render_pytest.py"), "--cases", cases, "--app", "CobroOrdenes", "--out", cls.out]))
        for rel, src in STUBS.items():  # stub framework next to the generated tree
            p = os.path.join(cls.out, rel)
            os.makedirs(os.path.dirname(p), exist_ok=True)
            with open(p, "w") as f:
                f.write(src)
        sys.path.insert(0, cls.out)
        importlib.invalidate_caches()

    @classmethod
    def tearDownClass(cls):
        sys.path.remove(cls.out)
        for m in [m for m in sys.modules if m.split(".")[0] in ("apps", "utils", "config", "playwright", "tests")]:
            del sys.modules[m]
        cls.tmp.cleanup()

    def run_test(self, token, driver):
        mod = self._load(token)
        fn = next(getattr(mod, n) for n in dir(mod) if n.startswith("test_"))
        return fn(driver)

    def _load(self, token):
        path = os.path.join(self.out, "tests", "CobroOrdenes", f"test_{token}.py")
        spec = importlib.util.spec_from_file_location(f"gen_{token}", path)
        mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(mod)
        return mod

    def test_report_and_layout(self):
        by = {r["case"]: r for r in self.report}
        self.assertEqual((by["DWQ-130"]["steps_mapped"], by["DWQ-130"]["pending"]), (6, []))
        self.assertEqual(by["DWQ-131"]["steps_mapped"], 5)
        self.assertEqual((by["DWQ-132"]["steps_mapped"], by["DWQ-132"]["pending"]), (5, []))
        self.assertEqual((by["DWQ-132"]["expected_asserted"], by["DWQ-132"]["expected"]), (5, 5))
        self.assertEqual((by["DWQ-130"]["expected_asserted"], by["DWQ-130"]["expected"]), (3, 3))
        m = {x["n"]: x for x in by["DWQ-130"]["map"]}  # what the live view shows: each step and its locator
        self.assertEqual((m["1"]["locator"], m["5"]["locator"], m["5"]["confirmed"]), (None, 'role=button[name="Agregar"]', False))
        for rel in ("apps/CobroOrdenes/data/dwq_130_data.csv", "apps/CobroOrdenes/data/expected_result.csv",
                    "apps/CobroOrdenes/locators/cobro_ordenes_locators.py", "apps/CobroOrdenes/modules/cobro_ordenes_module.py",
                    "tests/CobroOrdenes/test_dwq_130.py", "utils/test_files.py", "utils/network_mock.py"):
            self.assertTrue(os.path.exists(os.path.join(self.out, rel)), rel)
        with open(os.path.join(self.out, "apps/CobroOrdenes/data/dwq_130_data.csv")) as f:
            rows = list(csv.reader(f))
        self.assertEqual(rows, [["caso_id", "order_number", "store"], ["DWQ-130", "9800074297", "LIVR"]])

    def test_dwq_130_executes_the_steps_in_order(self):
        driver = mock.MagicMock()
        self.run_test("dwq_130", driver)
        driver.get.assert_called_once_with("https://portal.test/cobro_ordenes")
        page = driver.page
        page.fill.assert_called_once_with('role=textbox[name="order number" i]', "9800074297")
        page.select_option.assert_called_once_with('role=combobox[name="store" i]', value="LIVR")
        self.assertEqual([c.args[0] for c in page.click.call_args_list],
                         ['role=button[name="Agregar"]', 'role=button[name="Procesar"]'])
        page.locator.assert_any_call('role=button[name="Procesar"]')  # the is_disabled check on step 2
        driver.delete_all_cookies.assert_called_once()

        # "disabled before ... and enabled after": is_enabled is checked after Agregar and before Procesar is clicked;
        # "the order appears in <section>": the order number is looked up after the section title, not page-wide
        # (the portal's sample-CSV card shows the same numbers, so a page-wide check always passes)
        seq = [c[0] for c in page.mock_calls if c[0] in ("click", "locator().is_enabled", "locator().is_disabled")]
        self.assertEqual(seq, ["locator().is_disabled", "locator().is_disabled", "click", "locator().is_enabled", "click"])
        xp = [c.args[0] for c in page.locator.call_args_list if "following::" in c.args[0]]
        self.assertEqual(xp, ['xpath=//*[normalize-space(text())="Un vistazo a tus ordenes"]'
                              '/following::*[normalize-space(text())="9800074297"]'])

    def test_dwq_131_downloads_then_uploads_that_file(self):
        driver = mock.MagicMock()
        dl = driver.page.expect_download.return_value.__enter__.return_value.value
        dl.suggested_filename = "sample.csv"
        dl.save_as.side_effect = lambda p: open(p, "w").close()
        self.run_test("dwq_131", driver)
        uploaded = driver.page.set_input_files.call_args.args
        self.assertEqual(uploaded[0], "input[type='file']")
        self.assertTrue(uploaded[1].endswith("sample.csv"))
        self.assertEqual(driver.page.click.call_args_list[-1].args[0], 'role=button[name="Subir y Procesar"]')

    def test_dwq_132_installs_the_mock_and_builds_the_bad_uploads(self):
        driver = mock.MagicMock()
        self.run_test("dwq_132", driver)
        page = driver.page
        self.assertEqual(page.route.call_args.args[0], "**/*")  # safe default: every POST is simulated until narrowed
        first, second = (c.args[1] for c in page.set_input_files.call_args_list)
        self.assertEqual((first["name"], first["mimeType"]), ("evil.csv.exe", "application/octet-stream"))
        self.assertIn(b"\x00", first["buffer"])  # binary: can never be a valid CSV
        self.assertEqual((second["name"], second["mimeType"]), ("junk.csv", "text/csv"))
        text = second["buffer"].decode()
        self.assertTrue(text.startswith("order_number,store\n,LIVR\n"))      # empty order number
        self.assertIn("9800074297,XXXX\n", text)                              # unknown store
        self.assertIn("9" * 10000 + ",LIVR", text)                             # 10,000-character order number
        self.assertIn("'; DROP TABLE x;--,LIVR", text)                         # SQL injection string
        page.dblclick.assert_called_once_with('role=button[name="Subir y Procesar"]')

    def test_confirmed_file_overrides_guesses_and_switches_the_combobox_flow(self):
        with tempfile.TemporaryDirectory() as out:
            os.makedirs(os.path.join(out, "apps", "CobroOrdenes"))
            with open(os.path.join(out, "apps", "CobroOrdenes", "locators.confirmed.json"), "w") as f:
                json.dump({"locators": {"COBRO_ORDENES__INPUT_ORDER_NUMBER": "#orderNumber", "API_POST_PATRON": "**/uploadFile"},
                           "widgets": {"store": "combobox"}}, f)
            subprocess.check_call([sys.executable, os.path.join(HERE, "render_pytest.py"), "--cases", os.path.join(self.tmp.name, "cases"),
                                   "--app", "CobroOrdenes", "--out", out], stdout=subprocess.DEVNULL)
            loc = open(os.path.join(out, "apps/CobroOrdenes/locators/cobro_ordenes_locators.py"), encoding="utf-8").read()
            self.assertIn("COBRO_ORDENES__INPUT_ORDER_NUMBER = '#orderNumber'  # confirmado en el portal real", loc)
            self.assertIn("API_POST_PATRON = '**/uploadFile'  # confirmado", loc)
            self.assertIn("COBRO_ORDENES__SELECT_STORE = 'role=combobox[name=\"store\" i]'  # TODO", loc)  # not confirmed: still a flagged guess
            mod = open(os.path.join(out, "apps/CobroOrdenes/modules/cobro_ordenes_module.py"), encoding="utf-8").read()
            self.assertIn('get_by_role("option", name=store, exact=True).click()', mod)
            self.assertNotIn("select_option", mod)


if __name__ == "__main__":
    unittest.main()
