"""Recorder: you do one action by hand in a headed browser; this records what the page shows before and after it.

Read-only: it never clicks, types or submits. While it runs it records:
- every text and attribute change in the page, as it happens (a page-side observer), so a state that lasts less than
  a poll is still caught;
- what the page shows at each poll: its text lines (the whole page and its frames), headings, alerts, tables and the
  fields and buttons with enabled or disabled;
- the pixels: regions of the screen that changed with no text change (a badge's colour, a spinner), each named by the
  text under it and the heading above it.

  python3 record.py --base-url http://127.0.0.1:3000 --page /cobro_ordenes --out recording.json
"""
import argparse, json, os, sys, threading, time, io
from datetime import datetime, timezone

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from crawl import EXTRACT  # the crawler's own scan of the page's fields and buttons

CELL = 40        # a region is made of screen cells this many CSS pixels wide
CHANGED = 0.01   # a cell changed when this share of its pixels changed
MAX_REGIONS = 20

INSTALL = r"""() => {
  if (window.__hydraRec) return true;
  const log = []; window.__hydraRec = log;
  const clean = s => (s || '').replace(/\s+/g, ' ').trim();
  const anchorOf = el => {  // the nearest heading above the node, or the section's own label
    const sec = el && el.closest && el.closest('section,[role=region],article,[aria-label]');
    if (sec && sec.getAttribute('aria-label')) return sec.getAttribute('aria-label');
    let best = '';
    for (const h of document.querySelectorAll('h1,h2,h3,h4,h5,h6,[role=heading]')) {
      if (h.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_FOLLOWING) best = clean(h.innerText); else break;
    }
    return best;
  };
  const describe = el => (el.tagName || '').toLowerCase() + (el.getAttribute('role') ? '[' + el.getAttribute('role') + ']' : '') + ' ' + clean(el.innerText).slice(0, 60);
  const push = e => { log.push(Object.assign({t: Date.now()}, e)); if (log.length > 5000) log.splice(0, log.length - 5000); };
  new MutationObserver(muts => {
    for (const m of muts) {
      const el = m.target.nodeType === 1 ? m.target : m.target.parentElement;
      if (m.type === 'characterData') {
        const t = clean(m.target.data); if (t) push({kind: 'text', text: t.slice(0, 200), anchor: anchorOf(el)});
      } else if (m.type === 'childList') {
        for (const n of m.addedNodes) {
          const t = clean(n.innerText || n.textContent); if (t && t.length < 400) push({kind: 'added', text: t.slice(0, 200), anchor: anchorOf(n.nodeType === 1 ? n : n.parentElement)});
        }
      } else if (m.type === 'attributes') {
        push({kind: 'attr', name: m.attributeName, el: describe(el), anchor: anchorOf(el)});
      }
    }
  }).observe(document.body, {subtree: true, childList: true, characterData: true, attributes: true,
    attributeFilter: ['class', 'disabled', 'aria-disabled', 'aria-busy', 'aria-expanded', 'hidden', 'aria-hidden']});
  return true;
}"""

DRAIN = "() => { const l = window.__hydraRec || []; return l.splice(0, l.length); }"

SNAP = r"""() => {
  const vis = e => { const r = e.getBoundingClientRect(); return r.width > 0 && r.height > 0; };
  const txt = e => e.innerText.trim().replace(/\s+/g, ' ');
  return {
    lines: document.body.innerText.split('\n').map(s => s.trim()).filter(Boolean).slice(0, 2000),
    headings: [...document.querySelectorAll('h1,h2,h3,h4,[role=heading]')].filter(vis).map(txt).filter(Boolean),
    alerts: [...document.querySelectorAll('[role=alert],[role=status],[class*=toast],[class*=alert]')].filter(vis).map(e => txt(e).slice(0, 200)).filter(Boolean),
    tables: [...document.querySelectorAll('table')].filter(vis).map(t => txt(t).slice(0, 300)),
  };
}"""

AT_POINT = r"""([x, y]) => {
  const el = document.elementFromPoint(x, y);
  if (!el) return {text: '', anchor: ''};
  const clean = s => (s || '').replace(/\s+/g, ' ').trim();
  let heading = '';
  for (const h of document.querySelectorAll('h1,h2,h3,h4,h5,h6,[role=heading]')) {
    if (h.compareDocumentPosition(el) & Node.DOCUMENT_POSITION_FOLLOWING) heading = clean(h.innerText); else break;
  }
  return {text: clean(el.innerText).slice(0, 120), anchor: heading};
}"""


def snapshot(page):
    fields = {}
    for e in page.evaluate(EXTRACT):
        if e.get("name") and e.get("role") in ("textbox", "combobox", "button", "checkbox", "link"):
            fields[f"{e['role']}: {e['name']}"] = "disabled" if e.get("disabled") else "enabled"
    snap = page.evaluate(SNAP)
    snap["fields"] = fields
    for frame in page.frames[1:]:  # embedded pages: their text is part of what the person sees
        try:
            snap["lines"] += ["[frame] " + l for l in frame.evaluate(SNAP)["lines"]]
        except Exception:
            pass  # a frame that cannot be read (another origin's content) is named by its absence, not guessed
    return snap


def changed_regions(a, b, cell=CELL, share=CHANGED):
    """Regions of the screen that changed, as (x, y, w, h) boxes in CSS pixels. a and b are numpy arrays (grey)."""
    import numpy as np
    h, w = a.shape
    rows, cols = (h + cell - 1) // cell, (w + cell - 1) // cell
    grid = np.zeros((rows, cols), dtype=bool)
    for r in range(rows):
        for c in range(cols):
            ca = a[r * cell:(r + 1) * cell, c * cell:(c + 1) * cell].astype(int)
            cb = b[r * cell:(r + 1) * cell, c * cell:(c + 1) * cell].astype(int)
            if ca.size and (np.abs(ca - cb) > 24).mean() > share:
                grid[r, c] = True
    seen, boxes = np.zeros_like(grid), []
    for r in range(rows):
        for c in range(cols):
            if grid[r, c] and not seen[r, c]:
                stack, cells = [(r, c)], []
                seen[r, c] = True
                while stack:
                    y, x = stack.pop()
                    cells.append((y, x))
                    for dy, dx in ((1, 0), (-1, 0), (0, 1), (0, -1)):
                        ny, nx = y + dy, x + dx
                        if 0 <= ny < rows and 0 <= nx < cols and grid[ny, nx] and not seen[ny, nx]:
                            seen[ny, nx] = True
                            stack.append((ny, nx))
                ys, xs = [p[0] for p in cells], [p[1] for p in cells]
                boxes.append((min(xs) * cell, min(ys) * cell, (max(xs) - min(xs) + 1) * cell, (max(ys) - min(ys) + 1) * cell))
    return boxes[:MAX_REGIONS]


def grey(png_bytes):
    from PIL import Image
    import numpy as np
    return np.asarray(Image.open(io.BytesIO(png_bytes)).convert("L"))


def name_regions(page, boxes):
    named = []
    for x, y, w, h in boxes:
        at = page.evaluate(AT_POINT, [x + w // 2, y + h // 2])
        named.append({"box": [x, y, w, h], "text": at["text"], "anchor": at["anchor"]})
    return named


def diff(before, after):
    """What one step changed on the page, as lists of short texts. Empty when nothing changed."""
    b, a = before["fields"], after["fields"]
    d = {
        "fields_added": sorted(k for k in a if k not in b),
        "fields_removed": sorted(k for k in b if k not in a),
        "fields_changed": sorted(f"{k}: {b[k]} -> {a[k]}" for k in a if k in b and a[k] != b[k]),
        "headings_added": [h for h in after["headings"] if h not in before["headings"]],
        "alerts_added": [t for t in after["alerts"] if t not in before["alerts"]],
        "tables_added": [t for t in after["tables"] if t not in before["tables"]],
        "lines_added": [t for t in after["lines"] if t not in before["lines"]],
        "lines_removed": [t for t in before["lines"] if t not in after["lines"]],
    }
    return {k: v for k, v in d.items() if v}


def capture(page, stop, poll=1.0, out_regions=True):
    """Records the page until stop is set. Returns the recording document."""
    started = datetime.now(timezone.utc).isoformat()
    page.evaluate(INSTALL)
    start = last = snapshot(page)
    last_png = page.screenshot() if out_regions else None
    events, t0 = [], time.time()
    while not stop.is_set():
        page.wait_for_timeout(int(poll * 1000))
        page.evaluate(INSTALL)  # a navigation drops the observer; put it back
        mutations = page.evaluate(DRAIN)
        now = snapshot(page)
        changed = diff(last, now)
        if mutations:
            changed["mutations"] = mutations
        if out_regions:
            png = page.screenshot()
            if last_png is not None and png != last_png:
                boxes = changed_regions(grey(last_png), grey(png))
                if boxes:
                    changed["regions"] = name_regions(page, boxes)
            last_png = png
        if changed:
            events.append({"t": round(time.time() - t0, 1), **changed})
        last = now
    return {"started": started, "start": start, "events": events, "end": last}


def record(base_url, page_path, out, poll=1.0):
    from playwright.sync_api import sync_playwright
    with sync_playwright() as p:
        browser = p.chromium.launch(headless=False)
        page = browser.new_page()
        page.goto(base_url.rstrip("/") + page_path)
        page.wait_for_load_state("networkidle")
        stop = threading.Event()
        threading.Thread(target=lambda: (input("Do the one action in the browser, then press Enter here to stop...\n"), stop.set()), daemon=True).start()
        doc = capture(page, stop, poll)
        browser.close()
    doc = {"page": page_path, **doc}
    with open(out, "w", encoding="utf-8") as f:
        json.dump(doc, f, ensure_ascii=False, indent=2)
    print(f"recorded {len(doc['events'])} change(s) on {page_path} into {out}")
    return doc


if __name__ == "__main__":
    ap = argparse.ArgumentParser()
    ap.add_argument("--base-url", required=True)
    ap.add_argument("--page", required=True, help="the page path, e.g. /cobro_ordenes")
    ap.add_argument("--out", required=True)
    args = ap.parse_args()
    record(args.base_url, args.page, args.out)
