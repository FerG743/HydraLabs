"""best_locator: a data-testid that carries a record id (ULID, UUID, db number) is not trusted as stable."""
import os, sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from crawl import annotate, best_locator, path_under, remeasure  # noqa: E402


def b(**k):
    return best_locator({"testid": "", "id": "", "role": "", "name": "", "tag": "button", "type": "", **k})


def test_clean_testid_wins():
    assert b(testid="nav-sign-in") == ('[data-testid="nav-sign-in"]', "testid", True)
    assert b(testid="footer-2024")[2] is True  # a year is not a record id


def test_generated_testid_falls_back_to_role_and_name():
    assert b(testid="category-01M4YH6982NP1CKJVFTV5Y6VNB", role="checkbox", name="Drill") == \
        ('role=checkbox[name="Drill"]', "role+name", True)


def test_generated_testid_alone_is_used_but_flagged_weak():
    assert b(testid="product-01M4YH6982NP1CKJVFTV5Y6VNB")[1:] == ("testid", False)
    assert b(testid="row-3fa85f64-5717-4562-b3fc-2c963f66afa6")[2] is False


def test_the_sign_in_path_is_relative_to_the_base_url():
    assert path_under("https://qa.example/app", "https://qa.example/app/login") == "/login"
    assert path_under("https://qa.example/app/login", "https://qa.example/app/login") == "/"  # a base URL that already is the sign-in page
    assert path_under("http://127.0.0.1:3077", "http://127.0.0.1:3077/login?next=/home") == "/login"
    assert path_under("https://qa.example/app", "https://qa.example/app2/login") is None  # a sibling app, not a sub-path
    assert path_under("https://qa.example/app", "https://sso.example/app/login") is None  # single sign-on on another host



def test_a_selection_shows_what_it_adds_removes_and_changes():
    import crawl
    before = crawl.state_of([{"role": "textbox", "name": "Monto (BCD, 8 hex)"}, {"role": "combobox", "name": "Mensaje", "expanded": "false"}])
    after = crawl.state_of([{"role": "combobox", "name": "Mensaje", "expanded": "true"}, {"role": "textbox", "name": "Referencia_ACC (BCD, 24 hex)"}])
    d = crawl.diff_scans(before, after)
    assert d["adds"] == ["textbox:Referencia_ACC (BCD, 24 hex)"]
    assert d["removes"] == ["textbox:Monto (BCD, 8 hex)"]
    assert d["changes"] == ["combobox:Mensaje"]


def test_a_send_like_option_is_never_selected():
    import crawl
    assert crawl.SEND_WORDS.search("Enviar mensaje")
    assert not crawl.SEND_WORDS.search("Solicitud de Plan 08 (Compra Normal)")


def test_the_busiest_dropdown_is_picked_for_a_sweep_when_none_is_asked():
    import crawl
    els = [{"role": "combobox", "name": "Destino", "options": ["sim", "qa"]},
           {"role": "combobox", "name": "Mensaje", "options": ["Greet", "Plan 08", "Plan 11"]},
           {"role": "combobox", "name": "Solo", "options": ["uno"]},
           {"role": "textbox", "name": "Monto", "options": []}]
    assert crawl.pick_sweep(els) == "Mensaje"


def test_no_sweep_is_picked_when_no_dropdown_has_two_options():
    import crawl
    assert crawl.pick_sweep([{"role": "combobox", "name": "Solo", "options": ["uno"]}]) is None
    assert crawl.pick_sweep([{"role": "textbox", "name": "Monto"}]) is None


def test_a_message_only_field_is_kept_on_the_page_with_the_options_that_show_it():
    import crawl
    els = [{"role": "combobox", "name": "Mensaje"}, {"role": "textbox", "name": "Monto (BCD, 8 hex)"}]
    saludo = {"role": "textbox", "name": "Saludo (ASCII, 30 hex)", "locator": "x"}
    sweep = {"options": {
        "Greet": {"adds": ["textbox:Saludo (ASCII, 30 hex)"], "removes": ["textbox:Monto (BCD, 8 hex)"]},
        "Plan 08": {"adds": ["textbox:Saludo (ASCII, 30 hex)"], "removes": []},
    }}
    crawl.mark_sweep(els, sweep, {"Greet": [saludo], "Plan 08": [dict(saludo)]})
    added = [e for e in els if e["name"].startswith("Saludo")]
    assert len(added) == 1 and added[0]["shown_when"] == ["Greet", "Plan 08"]
    monto = next(e for e in els if e["name"].startswith("Monto"))
    assert monto["hidden_when"] == ["Greet"] and "shown_when" not in monto
    assert "hidden_when" not in next(e for e in els if e["name"] == "Mensaje")


def test_a_field_already_on_the_page_is_not_duplicated():
    import crawl
    els = [{"role": "textbox", "name": "Monto (BCD, 8 hex)"}]
    crawl.mark_sweep(els, {"options": {"Greet": {"adds": ["textbox:Monto (BCD, 8 hex)"]}}},
                     {"Greet": [{"role": "textbox", "name": "Monto (BCD, 8 hex)"}]})
    assert len(els) == 1 and "shown_when" not in els[0]


def test_a_button_that_starts_sends_adds_or_changes_the_theme_is_never_opened():
    import crawl
    for name in ("Iniciar stub (ser el issuer)", "Agregar", "Enviar", "Procesar", "Descargar CSV", "Cambiar a modo oscuro", "Cerrar sesión"):
        assert crawl.SEND_WORDS.search(name) or crawl.PANEL_SKIP.search(name), name


def test_the_panel_buttons_are_still_opened():
    import crawl
    for name in ("Configurar servidor", "Diccionario", "Config", "Aprobada", "Aplicar a todos"):
        assert not (crawl.SEND_WORDS.search(name) or crawl.PANEL_SKIP.search(name)), name


class FakePage:
    """Counts what Playwright would match: only the visible copies, given here per base locator."""
    def __init__(self, counts):
        self.counts = counts

    def locator(self, sel):
        base = sel.split(" >> ")[0]
        return type("L", (), {"count": lambda _: self.counts.get(base, 0)})()


def els(*names):
    return [{"testid": "", "id": "", "role": "button", "name": n, "tag": "button", "type": ""} for n in names]


def test_repeated_controls_get_their_visible_position():
    got = annotate(els("Ver", "Ver", "Cobrar"), FakePage({'role=button[name="Ver"]': 2}))
    assert [e["locator"] for e in got] == ['role=button[name="Ver"] >> visible=true >> nth=0',
                                           'role=button[name="Ver"] >> visible=true >> nth=1', 'role=button[name="Cobrar"]']
    assert all(e["unique"] for e in got) and [e["stable"] for e in got] == [False, False, True]  # a position is still weak


def test_a_count_playwright_disagrees_with_leaves_the_control_shared():
    got = annotate(els("Ver", "Ver"), FakePage({'role=button[name="Ver"]': 3}))  # a hidden or looser match: the index would be wrong
    assert [e["unique"] for e in got] == [False, False] and ">>" not in got[0]["locator"]
    assert [e["unique"] for e in annotate(els("Ver", "Ver"))] == [False, False]  # no page: nothing to check against


class UnstableIdTest(__import__("unittest").TestCase):
    def test_react_use_id_is_not_trusted(self):
        from crawl import UNSTABLE_ID
        for bad in (":R6qmjb77rmj6:-form-item", ":r1:", "«r3»", "radix-:r2:-trigger"):
            self.assertTrue(UNSTABLE_ID.search(bad), bad)
        for good in ("orderNumber", "name", "sku-1"):
            self.assertFalse(UNSTABLE_ID.search(good), good)


def test_boxes_are_measured_again_as_the_page_stands_now():
    els = [{"tag": "button", "role": "button", "name": "Ver", "id": None, "rect": {"x": 0, "y": 10, "w": 5, "h": 5}},
           {"tag": "button", "role": "button", "name": "Ver", "id": None, "rect": {"x": 0, "y": 20, "w": 5, "h": 5}},
           {"tag": "input", "role": "textbox", "name": "Puerto", "id": None, "rect": {"x": 1, "y": 1, "w": 5, "h": 5}}]
    fresh = [{"tag": "button", "role": "button", "name": "Ver", "id": None, "rect": {"x": 0, "y": 900, "w": 5, "h": 5}},
             {"tag": "button", "role": "button", "name": "Ver", "id": None, "rect": {"x": 0, "y": 950, "w": 5, "h": 5}}]
    remeasure(els, fresh)
    assert [e["rect"]["y"] for e in els] == [900, 950, 0] and els[2]["rect"]["w"] == 0
