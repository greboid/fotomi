// Package geocode resolves coordinates to the nearest city using GeoNames data, as Immich does.
package geocode

import (
	"archive/zip"
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	citiesFile    = "cities500.zip"
	admin1File    = "admin1CodesASCII.txt"
	countriesFile = "countryInfo.txt"
	// maxDistance is how far a city may be from the coordinates, in kilometres.
	maxDistance = 25.0
	earthRadius = 6371.0
)

type Place struct {
	City    string
	State   string
	Country string
}

type city struct {
	lat, lon float64
	place    *Place
}

type Geocoder struct {
	// Cells are one degree square, keyed by cellKey.
	cells map[int][]city
}

func cellKey(lat, lon int) int {
	return (lat+90)*360 + (lon+180+360)%360
}

// Load downloads any missing data files from baseURL into dir, unless baseURL is empty.
func Load(ctx context.Context, dir, baseURL string) (*Geocoder, error) {
	for _, f := range []string{citiesFile, admin1File, countriesFile} {
		if err := ensureFile(ctx, dir, baseURL, f); err != nil {
			return nil, err
		}
	}
	countries, err := readCountries(filepath.Join(dir, countriesFile))
	if err != nil {
		return nil, err
	}
	admin1, err := readAdmin1(filepath.Join(dir, admin1File))
	if err != nil {
		return nil, err
	}
	return readCities(filepath.Join(dir, citiesFile), countries, admin1)
}

func ensureFile(ctx context.Context, dir, baseURL, name string) error {
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	if baseURL == "" {
		return fmt.Errorf("%s is missing and downloads are disabled", path)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	url := strings.TrimSuffix(baseURL, "/") + "/" + name
	slog.Info("Downloading geocoding data", "url", url)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("downloading %s: %w", url, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading %s: %s", url, res.Status)
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, res.Body)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("downloading %s: %w", url, err)
	}
	return os.Rename(tmp, path)
}

// eachLine calls fn with the tab-separated fields of each line that is not a comment.
func eachLine(r io.Reader, fn func([]string)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' {
			continue
		}
		fn(strings.Split(line, "\t"))
	}
	return sc.Err()
}

func readCountries(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m := map[string]string{}
	err = eachLine(f, func(fields []string) {
		if len(fields) > 4 {
			m[fields[0]] = fields[4]
		}
	})
	return m, err
}

// readAdmin1 keys names by "<country>.<admin1 code>".
func readAdmin1(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m := map[string]string{}
	err = eachLine(f, func(fields []string) {
		if len(fields) > 1 {
			m[fields[0]] = fields[1]
		}
	})
	return m, err
}

func readCities(path string, countries, admin1 map[string]string) (*Geocoder, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	var entry *zip.File
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, ".txt") {
			entry = f
			break
		}
	}
	if entry == nil {
		return nil, fmt.Errorf("%s has no cities list", path)
	}
	r, err := entry.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()

	g := &Geocoder{cells: map[int][]city{}}
	// Cities share Place values per state.
	places := map[[3]string]*Place{}
	err = eachLine(r, func(fields []string) {
		if len(fields) < 11 {
			return
		}
		lat, err1 := strconv.ParseFloat(fields[4], 64)
		lon, err2 := strconv.ParseFloat(fields[5], 64)
		if err1 != nil || err2 != nil {
			return
		}
		cc := fields[8]
		// Like Immich, skip historical places, and sections of cities except in Australia.
		if (fields[7] == "PPLX" && cc != "AU") || fields[7] == "PPLH" {
			return
		}
		key := [3]string{fields[1], admin1[cc+"."+fields[10]], countries[cc]}
		p := places[key]
		if p == nil {
			p = &Place{City: key[0], State: key[1], Country: key[2]}
			places[key] = p
		}
		k := cellKey(int(math.Floor(lat)), int(math.Floor(lon)))
		g.cells[k] = append(g.cells[k], city{lat: lat, lon: lon, place: p})
	})
	if err != nil {
		return nil, err
	}
	if len(g.cells) == 0 {
		return nil, errors.New("no cities were loaded")
	}
	return g, nil
}

// Lookup returns the nearest city within 25 km.
func (g *Geocoder) Lookup(lat, lon float64) (Place, bool) {
	if math.IsNaN(lat) || math.IsNaN(lon) || lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return Place{}, false
	}
	// A degree of longitude narrows towards the poles, so search more cells there.
	latSpan := 1
	lonSpan := 1
	if c := math.Cos(lat * math.Pi / 180); c > 0 {
		lonSpan = min(180, int(math.Ceil(maxDistance/(111.32*c))))
	} else {
		lonSpan = 180
	}
	cy, cx := int(math.Floor(lat)), int(math.Floor(lon))
	best, bestDist := (*Place)(nil), maxDistance
	for y := cy - latSpan; y <= cy+latSpan; y++ {
		if y < -90 || y >= 90 {
			continue
		}
		for x := cx - lonSpan; x <= cx+lonSpan; x++ {
			for _, c := range g.cells[cellKey(y, x)] {
				if d := distance(lat, lon, c.lat, c.lon); d <= bestDist {
					best, bestDist = c.place, d
				}
			}
		}
	}
	if best == nil {
		return Place{}, false
	}
	return *best, true
}

// distance is the great-circle distance in kilometres.
func distance(lat1, lon1, lat2, lon2 float64) float64 {
	const rad = math.Pi / 180
	dLat := (lat2 - lat1) * rad
	dLon := (lon2 - lon1) * rad
	a := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dLon/2)*math.Sin(dLon/2)
	return 2 * earthRadius * math.Asin(math.Sqrt(min(1, a)))
}
