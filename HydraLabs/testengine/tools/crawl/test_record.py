import unittest
from record import diff


def snap(fields=None, headings=(), alerts=(), tables=()):
    return {"fields": fields or {}, "headings": list(headings), "alerts": list(alerts), "tables": list(tables), "lines": []}


class DiffTest(unittest.TestCase):
    def test_nothing_changed_is_empty(self):
        s = snap({"button: Procesar": "enabled"})
        self.assertEqual(diff(s, s), {})

    def test_a_button_that_goes_disabled_and_a_new_table_are_reported(self):
        before = snap({"button: Procesar": "enabled"})
        after = snap({"button: Procesar": "disabled"}, tables=["Orden 9800074297 Procesada"])
        d = diff(before, after)
        self.assertEqual(d["fields_changed"], ["button: Procesar: enabled -> disabled"])
        self.assertEqual(d["tables_added"], ["Orden 9800074297 Procesada"])

    def test_a_new_heading_and_alert_are_reported(self):
        d = diff(snap(headings=["Cobro"]), snap(headings=["Cobro", "Resultados"], alerts=["Procesado"]))
        self.assertEqual(d["headings_added"], ["Resultados"])
        self.assertEqual(d["alerts_added"], ["Procesado"])


    def test_text_that_appears_and_goes_is_reported(self):
        before = snap()
        before["lines"] = ["Un vistazo a tus ordenes", "No hay resultados disponibles"]
        after = snap()
        after["lines"] = ["Un vistazo a tus ordenes", "9800074297 Completado"]
        d = diff(before, after)
        self.assertEqual(d["lines_added"], ["9800074297 Completado"])
        self.assertEqual(d["lines_removed"], ["No hay resultados disponibles"])


class RegionTest(unittest.TestCase):
    def test_a_changed_block_is_one_region(self):
        import numpy as np
        from record import changed_regions
        a = np.full((200, 300), 40, dtype=np.uint8)
        b = a.copy()
        b[40:100, 60:160] = 200
        self.assertEqual(changed_regions(a, b), [(40, 40, 120, 80)])

    def test_no_change_is_no_region(self):
        import numpy as np
        from record import changed_regions
        a = np.zeros((100, 100), dtype=np.uint8)
        self.assertEqual(changed_regions(a, a.copy()), [])


if __name__ == "__main__":
    unittest.main()
