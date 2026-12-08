package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// A to-confirm case's first run records the page right before its last step and right after it (observed.json): what
// is new is what that step triggered. These pick the expected results from it, so a passing first run confirms itself.

var doneLine = regexp.MustCompile(`(?i)complet|exitos|success|finaliz|aprobad`)
var failedLine = regexp.MustCompile(`(?i)\berror\b|fall[óo]|failed`)

// autoPicks: at most 3 expected results from what the last step added, never a value that changes per run:
//  1. a line saying the work finished ("Proceso completado"),
//  2. the status cell of the row it added ("Cobrado": no digits, not a column name, not a remembered value),
//  3. a value the case remembered earlier that shows up again ([ORDEN_GENERADA]: checked against each run's own),
//     ids (with digits) first.
//
// Nothing is picked when the step ended in an error; why says so.
func autoPicks(o observedRun) (picks []string, why string) {
	for _, l := range o.Lines {
		if failedLine.MatchString(l) {
			return nil, fmt.Sprintf("the last step ended in an error (%q): the expected results stay to confirm", l)
		}
	}
	add := func(p string) {
		if len(picks) < 3 && p != "" && !slices.Contains(picks, p) {
			picks = append(picks, p)
		}
	}
	for _, l := range stableLines(o.Lines) {
		if doneLine.MatchString(l) {
			add(l)
			break
		}
	}
	remembered := map[string]bool{}
	for _, v := range o.Remembered {
		remembered[v] = true
	}
	cells := firstRow(pageResult{Lines: o.Lines, Columns: o.Columns})
	for _, col := range o.Columns {
		if v := cells[col]; v != "" && len(v) <= 30 && !strings.ContainsAny(v, "0123456789") && !remembered[v] && !slices.Contains(o.Columns, v) {
			add(v)
			break
		}
	}
	names := make([]string, 0, len(o.Remembered))
	for n := range o.Remembered {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		di, dj := strings.ContainsAny(o.Remembered[names[i]], "0123456789"), strings.ContainsAny(o.Remembered[names[j]], "0123456789")
		return di && !dj || di == dj && names[i] < names[j]
	})
	for _, n := range names {
		v := o.Remembered[n]
		for _, l := range o.Lines {
			if v != "" && strings.Contains(l, v) {
				add("[" + n + "]")
				break
			}
		}
	}
	if len(picks) == 0 {
		return nil, "nothing the last step added could be told apart from values that change per run: the expected results stay to confirm"
	}
	return picks, ""
}

// autoConfirm: after a passing run of a to-confirm case, its expected results become what that run's last step
// triggered. Returns a note for the run's detail ("" when there was nothing to confirm).
func (c Config) autoConfirm(key string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(c.bundleDir(key), "observed.json"))
	if err != nil {
		return "", nil
	}
	md, err := os.ReadFile(filepath.Join(c.localCaseDir(), key+".md"))
	if err != nil || !strings.Contains(string(md), toConfirm) {
		return "", nil
	}
	var o observedRun
	if err := json.Unmarshal(raw, &o); err != nil {
		return "", fmt.Errorf("observed.json: %w", err)
	}
	picks, why := autoPicks(o)
	if picks == nil {
		return why, nil
	}
	if err := c.confirmExpected(key, picks, nil); err != nil {
		return "", err
	}
	return "expected results confirmed from what the last step changed: " + strings.Join(picks, " · "), nil
}
