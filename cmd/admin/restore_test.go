package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Every file that is not one whole export of this version is refused, and says so, before the database is asked.
func TestImportRefusesOtherFiles(t *testing.T) {
	t.Setenv("ADMIN_DATABASE_URL", "")
	dir := t.TempDir()
	for name, content := range map[string]string{
		"empty":            "",
		"only spaces":      " \n",
		"null":             "null",
		"a list":           "[]",
		"empty object":     "{}",
		"older version":    strings.Replace(goodExport, `"version":1`, `"version":0`, 1),
		"no version":       strings.Replace(goodExport, `"version":1,`, ``, 1),
		"version as text":  strings.Replace(goodExport, `"version":1`, `"version":"1"`, 1),
		"without sums":     strings.Replace(goodExport, `"views":{"sites":7,"dailyTotals":7,"dailyBreakdown":7},`, ``, 1),
		"site twice":       strings.Replace(goodExport, `"sites":[{`, `"sites":[{"siteId":"a","totalViews":0},{`, 1),
		"still encrypted":  "\x30\x82\x01\x00\x06\x0b",
		"marked as UTF-8":  "\ufeff" + goodExport,
		"number too large": strings.Replace(goodExport, `"totalViews":6`, `"totalViews":99999999999999999999`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(dir, "counts.json")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := run(t.Context(), []string{"import", "-in", path}, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "damaged or no export") {
				t.Errorf("error = %v, want a refusal", err)
			}
		})
	}
	for _, path := range []string{dir, filepath.Join(dir, "missing.json")} {
		if err := run(t.Context(), []string{"import", "-in", path}, &strings.Builder{}); err == nil {
			t.Errorf("%s was accepted", path)
		}
	}
}

var numbers = regexp.MustCompile(`"(\w+)":(\d+)`)

// A changed count is found, because the file also holds the sums. Settings and starting counts are in no sum.
func TestImportFindsEveryChangedCount(t *testing.T) {
	checked := 0
	for _, at := range numbers.FindAllStringSubmatchIndex(goodExport, -1) {
		name, number := goodExport[at[2]:at[3]], goodExport[at[4]:at[5]]
		if slices.Contains([]string{"refreshSeconds", "windowMinutes", "startingViews", "startingUniques"}, name) {
			continue
		}
		checked++
		if _, err := readBackup(strings.NewReader(goodExport[:at[4]] + "1" + number + goodExport[at[5]:])); err == nil {
			t.Errorf("%s was changed at byte %d without an error", name, at[4])
		}
	}
	if checked != 17 {
		t.Errorf("%d numbers were checked, want 17", checked)
	}
}
