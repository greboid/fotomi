package geocode

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestData(t *testing.T, dir string) {
	t.Helper()
	cities := []string{
		// geonameid, name, asciiname, alternatenames, lat, lon, class, code, country, cc2, admin1
		"1\tLondon\tLondon\t\t51.50853\t-0.12574\tP\tPPLC\tGB\t\tENG",
		"2\tCambridge\tCambridge\t\t52.2\t0.11667\tP\tPPLA2\tGB\t\tENG",
		"3\tSuva\tSuva\t\t-18.14161\t178.44149\tP\tPPLC\tFJ\t\t01",
		"4\tLevuka\tLevuka\t\t-17.68\t-179.9\tP\tPPLA\tFJ\t\t02",
	}
	f, err := os.Create(filepath.Join(dir, citiesFile))
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, _ := zw.Create("cities500.txt")
	_, _ = w.Write([]byte(strings.Join(cities, "\n") + "\n"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	_ = os.WriteFile(filepath.Join(dir, admin1File), []byte("GB.ENG\tEngland\tEngland\t6269131\nFJ.01\tCentral\tCentral\t1\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, countriesFile), []byte("#ISO\tISO3\tISO-Numeric\tfips\tCountry\nGB\tGBR\t826\tUK\tUnited Kingdom\nFJ\tFJI\t242\tFJ\tFiji\n"), 0o600)
}

func TestLookup(t *testing.T) {
	dir := t.TempDir()
	writeTestData(t, dir)
	g, err := Load(context.Background(), dir, "")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		lat, lon float64
		want     Place
		found    bool
	}{
		{"central London", 51.5, -0.1, Place{"London", "England", "United Kingdom"}, true},
		{"near Cambridge", 52.25, 0.1, Place{"Cambridge", "England", "United Kingdom"}, true},
		{"open sea", 50.0, -5.0, Place{}, false},
		{"across the antimeridian", -17.68, 179.95, Place{"Levuka", "", "Fiji"}, true},
	}
	for _, tt := range tests {
		got, ok := g.Lookup(tt.lat, tt.lon)
		if ok != tt.found || got != tt.want {
			t.Errorf("%s: Lookup(%v, %v) = %+v, %v; want %+v, %v", tt.name, tt.lat, tt.lon, got, ok, tt.want, tt.found)
		}
	}
}

func TestLoadWithoutDataOrURL(t *testing.T) {
	if _, err := Load(context.Background(), t.TempDir(), ""); err == nil {
		t.Fatal("expected an error when data is missing and downloads are disabled")
	}
}
