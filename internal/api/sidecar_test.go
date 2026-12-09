package api

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

const uploadSidecar = `<x:xmpmeta xmlns:x="adobe:ns:meta/">
 <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
  <rdf:Description rdf:about="" xmlns:exif="http://ns.adobe.com/exif/1.0/" xmlns:tiff="http://ns.adobe.com/tiff/1.0/"
   exif:DateTimeOriginal="2019-07-01T09:15:00+01:00" exif:GPSLatitude="51,30.0N" exif:GPSLongitude="0,6.0W"
   tiff:Model="Sidecar Cam"/>
 </rdf:RDF>
</x:xmpmeta>`

func TestSidecars(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.loginAs("a@example.com")

	var withSidecar, plain uploadResponse
	if code := ts.uploadFiles(map[string][]byte{"assetData": testJPEG(t, 10), "sidecarData": []byte(uploadSidecar)},
		"a.jpg", "2024-01-01T00:00:00.000Z", nil, &withSidecar); code != http.StatusCreated {
		t.Fatalf("upload with sidecar: %d", code)
	}
	ts.upload("b.jpg", testJPEG(t, 20), "2024-01-02T00:00:00.000Z", &plain)

	var dto assetDTO
	ts.do(http.MethodGet, "/api/assets/"+withSidecar.ID, nil, &dto)
	if dto.FileCreatedAt != "2019-07-01T08:15:00.000Z" || dto.LocalDateTime != "2019-07-01T09:15:00.000Z" ||
		dto.ExifInfo.Latitude == nil || *dto.ExifInfo.Latitude != 51.5 || *dto.ExifInfo.Longitude != -0.1 ||
		dto.ExifInfo.Model == nil || *dto.ExifInfo.Model != "Sidecar Cam" {
		t.Fatalf("asset with sidecar: %+v %+v", dto, dto.ExifInfo)
	}

	a, err := ts.store.AssetByID(t.Context(), withSidecar.ID)
	if err != nil || a.SidecarPath == nil || *a.SidecarPath != a.OriginalPath+".xmp" {
		t.Fatalf("stored sidecar path: %v %v", a.SidecarPath, err)
	}
	sidecar := ts.api.library.Path(*a.SidecarPath)

	ts.do(http.MethodPut, "/api/assets", map[string]any{"ids": []string{withSidecar.ID, plain.ID}, "latitude": -33.5, "longitude": 151.25}, nil)
	data, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatal(err)
	}
	if out := string(data); !strings.Contains(out, `exif:GPSLatitude="33,30.000000S"`) || !strings.Contains(out, `exif:GPSLongitude="151,15.000000E"`) ||
		!strings.Contains(out, `tiff:Model="Sidecar Cam"`) || strings.Contains(out, "51,30.0N") {
		t.Errorf("updated sidecar:\n%s", out)
	}

	b, err := ts.store.AssetByID(t.Context(), plain.ID)
	if err != nil || b.SidecarPath == nil {
		t.Fatalf("created sidecar path: %v %v", b.SidecarPath, err)
	}
	if data, err := os.ReadFile(ts.api.library.Path(*b.SidecarPath)); err != nil || !strings.Contains(string(data), "33,30.000000S") {
		t.Errorf("created sidecar: %v\n%s", err, data)
	}

	ts.do(http.MethodDelete, "/api/assets", map[string]any{"ids": []string{withSidecar.ID}, "force": true}, nil)
	if _, err := os.Stat(sidecar); !os.IsNotExist(err) {
		t.Errorf("sidecar not removed with its asset: %v", err)
	}
}
