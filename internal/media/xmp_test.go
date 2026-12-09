package media

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A darktable-style sidecar with properties as attributes and elements across two descriptions.
const testSidecar = `<?xml version="1.0" encoding="UTF-8"?>
<x:xmpmeta xmlns:x="adobe:ns:meta/" x:xmptk="XMP Core 4.4.0-Exiv2">
 <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
  <rdf:Description rdf:about=""
    xmlns:exif="http://ns.adobe.com/exif/1.0/"
    xmlns:darktable="http://darktable.sf.net/"
    xmlns:tiff="http://ns.adobe.com/tiff/1.0/"
    exif:DateTimeOriginal="2021-06-05T14:30:00+02:00"
    exif:GPSLatitude="51,30.0000N"
    darktable:history_end="3">
   <tiff:Make>Canon</tiff:Make>
   <darktable:history>
    <rdf:Seq>
     <rdf:li darktable:operation="exposure" darktable:note="a &amp; b"/>
    </rdf:Seq>
   </darktable:history>
  </rdf:Description>
  <rdf:Description rdf:about="" xmlns:e="http://ns.adobe.com/exif/1.0/" e:GPSLongitude="0,7.5W">
   <e:GPSAltitude>10/1</e:GPSAltitude>
  </rdf:Description>
 </rdf:RDF>
</x:xmpmeta>
`

func TestReadSidecar(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.jpg.xmp")
	if err := os.WriteFile(path, []byte(testSidecar), 0o600); err != nil {
		t.Fatal(err)
	}
	md, err := ReadSidecar(path)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2021, 6, 5, 12, 30, 0, 0, time.UTC)
	if md.CapturedAt == nil || !md.CapturedAt.Equal(want) {
		t.Errorf("captured at %v, want %v", md.CapturedAt, want)
	}
	if md.Latitude == nil || *md.Latitude != 51.5 || md.Longitude == nil || *md.Longitude != -0.125 {
		t.Errorf("location %v, %v", md.Latitude, md.Longitude)
	}
	if md.Make != "Canon" || md.Model != "" {
		t.Errorf("make %q model %q", md.Make, md.Model)
	}
}

func TestParseXMPCoordinate(t *testing.T) {
	for in, want := range map[string]float64{"51,30.5N": 51.508333, "33,52,10S": -33.869444, "-0.125": -0.125, "151.2E": 151.2} {
		got, ok := parseXMPCoordinate(in, 180)
		if !ok || got-want > 1e-5 || want-got > 1e-5 {
			t.Errorf("parseXMPCoordinate(%q) = %v, %v; want %v", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "abc", "95,0N"} {
		if _, ok := parseXMPCoordinate(in, 90); ok {
			t.Errorf("parseXMPCoordinate(%q) succeeded", in)
		}
	}
}

func TestWriteSidecarLocation(t *testing.T) {
	dir := t.TempDir()

	created := filepath.Join(dir, "new.jpg.xmp")
	if err := WriteSidecarLocation(created, -33.8688, 151.2093); err != nil {
		t.Fatal(err)
	}
	md, err := ReadSidecar(created)
	if err != nil {
		t.Fatal(err)
	}
	if md.Latitude == nil || *md.Latitude-(-33.8688) > 1e-6 || *md.Longitude-151.2093 > 1e-6 {
		t.Errorf("new sidecar location %v, %v", md.Latitude, md.Longitude)
	}

	existing := filepath.Join(dir, "a.jpg.xmp")
	if err := os.WriteFile(existing, []byte(testSidecar), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteSidecarLocation(existing, 48.8584, 2.2945); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(existing)
	out := string(data)
	if n := strings.Count(out, "GPSLatitude"); n != 1 {
		t.Errorf("GPSLatitude appears %d times:\n%s", n, out)
	}
	if n := strings.Count(out, "GPSLongitude"); n != 1 {
		t.Errorf("GPSLongitude appears %d times:\n%s", n, out)
	}
	for _, keep := range []string{`darktable:note="a &amp; b"`, "<tiff:Make>Canon</tiff:Make>", "<e:GPSAltitude>10/1</e:GPSAltitude>",
		`x:xmptk="XMP Core 4.4.0-Exiv2"`, `exif:DateTimeOriginal="2021-06-05T14:30:00+02:00"`} {
		if !strings.Contains(out, keep) {
			t.Errorf("rewritten sidecar lost %q:\n%s", keep, out)
		}
	}
	md, err = ReadSidecar(existing)
	if err != nil {
		t.Fatal(err)
	}
	if md.Latitude == nil || md.Longitude == nil || *md.Latitude-48.8584 > 1e-6 || 48.8584-*md.Latitude > 1e-6 ||
		*md.Longitude-2.2945 > 1e-6 || 2.2945-*md.Longitude > 1e-6 || md.Make != "Canon" {
		t.Errorf("rewritten sidecar: %+v, %v, %v", md, *md.Latitude, *md.Longitude)
	}

	if err := os.WriteFile(existing, []byte("<x:xmpmeta xmlns:x=\"adobe:ns:meta/\"/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteSidecarLocation(existing, 1, 1); err == nil {
		t.Error("expected an error for a sidecar without rdf:Description")
	}
}
