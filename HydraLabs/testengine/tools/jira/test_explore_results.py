"""Recording what a button shows: the result drafts read (explore.py --results)."""
import http.server, importlib.util, json, os, subprocess, sys, tempfile, threading, unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import explore  # noqa: E402

PAGE = b"""<!doctype html><html><body>
<p>12/7/2026 Error en el proceso</p>
<label for=sku>SKU 1</label><input id=sku>
<button onclick="document.getElementById('out').innerHTML = '<p>Procesando...</p><p>30.0%</p>'; setTimeout(() => document.getElementById('out').innerHTML =
  '<p>Ordenes enviadas exitosamente</p><table><thead><tr><th></th><th>Orden #</th><th>Tienda</th></tr></thead>' +
  '<tbody><tr><td>+</td><td>98000' + document.getElementById('sku').value + '</td><td>0001</td></tr></tbody></table>', 3000)">Enviar 1 Orden</button>
<div id=out></div></body></html>"""


class ResultOfTest(unittest.TestCase):
    def test_only_what_appeared(self):
        before = {"lines": ["SKU 1", "Enviar"], "rows": [{"label": "A", "value": "1"}], "columns": []}
        after = {"lines": ["SKU 1", "Enviar", "Hecho", "ab" * 20, "x" * 130],
                 "rows": [{"label": "A", "value": "1"}, {"label": "A", "value": "2"}], "columns": ["Orden #"]}
        r = explore.result_of(before, after, "/P", 'Click "Enviar".')
        self.assertEqual((r["lines"], r["rows"], r["columns"]), (["Hecho"], [{"label": "A", "value": "2"}], ["Orden #"]))

    def test_a_newer_recording_replaces_the_same_click(self):
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, "appmap", "App.results.json")
            explore.merge_result(p, {"page": "/P", "after": "x", "lines": ["old"]})
            explore.merge_result(p, {"page": "/Q", "after": "x", "lines": []})
            explore.merge_result(p, {"page": "/p", "after": "x", "lines": ["new"]})
            rs = json.load(open(p))
        self.assertEqual([(r["page"], r["lines"]) for r in rs], [("/p", ["new"]), ("/Q", [])])


class RecordTest(unittest.TestCase):
    def test_records_the_table_a_button_fills(self):
        if importlib.util.find_spec("playwright") is None:
            self.skipTest("playwright not installed")

        class H(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response(200)
                self.send_header("Content-Type", "text/html")
                self.end_headers()
                self.wfile.write(PAGE)

            def log_message(self, *a):
                pass

        srv = http.server.HTTPServer(("127.0.0.1", 0), H)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        try:
            with tempfile.TemporaryDirectory() as d:
                results = os.path.join(d, "App.results.json")
                env = os.path.join(d, ".env")
                open(env, "w").write("SKU=74297\n")
                # its own process: playwright's sync API cannot run inside another test's event loop
                subprocess.check_output([sys.executable, os.path.join(HERE, "explore.py"), "--crawl", "unused", "--path", "/Generacion",
                                         "--base-url", f"http://127.0.0.1:{srv.server_port}", "--env", env, "--value", "SKU 1=SKU",
                                         "--click", "Enviar 1 Orden", "--allow-writes", "--results", results])
                r = json.load(open(results))[0]
        finally:
            srv.shutdown()
        self.assertEqual((r["page"], r["after"]), ("/Generacion", 'Click "Enviar 1 Orden".'))
        self.assertEqual(r["columns"], ["Orden #", "Tienda"])
        self.assertIn("Ordenes enviadas exitosamente", r["lines"])
        self.assertTrue(any("9800074297" in l for l in r["lines"]), r["lines"])  # the typed value reached the page (a table row reads as one line)

    def test_refused_without_allow_writes(self):
        p = subprocess.run([sys.executable, os.path.join(HERE, "explore.py"), "--crawl", "x", "--path", "/P", "--base-url",
                            "http://127.0.0.1:1", "--click", "Enviar", "--results", "r.json"], capture_output=True, text=True)
        self.assertNotEqual(p.returncode, 0)
        self.assertIn("refused", p.stderr)


if __name__ == "__main__":
    unittest.main()
