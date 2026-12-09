package api

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"g5d.dev/fotomi/internal/store"
)

func seedPerson(t *testing.T, s *store.Store, owner string, assetIDs ...string) (*store.Person, []*store.AssetFace) {
	t.Helper()
	ctx := context.Background()
	var faces []*store.AssetFace
	for _, id := range assetIDs {
		stored, _, err := s.SetFaces(ctx, id, "test", []*store.AssetFace{{
			OwnerID: owner, ImageWidth: 100, ImageHeight: 80, X1: 10, Y1: 10, X2: 40, Y2: 50, Score: 0.9,
			Embedding: []float32{1, 0},
		}})
		if err != nil {
			t.Fatal(err)
		}
		faces = append(faces, stored...)
	}
	p, err := s.CreatePerson(ctx, owner, &faces[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, f := range faces[1:] {
		ids = append(ids, f.ID)
	}
	if err := s.AssignFaces(ctx, owner, ids, &p.ID); err != nil {
		t.Fatal(err)
	}
	return p, faces
}

func TestPeople(t *testing.T) {
	ts := newTestServer(t, nil)
	user := ts.loginAs("a@example.com")
	var a, b uploadResponse
	ts.upload("a.jpg", testJPEG(t, 10), "2024-01-01T00:00:00.000Z", &a)
	ts.upload("b.jpg", testJPEG(t, 20), "2024-01-02T00:00:00.000Z", &b)
	p, _ := seedPerson(t, ts.store, user.ID, a.ID, b.ID)

	var people struct {
		Total  int         `json:"total"`
		People []personDTO `json:"people"`
	}
	if code := ts.do(http.MethodGet, "/api/people", nil, &people); code != http.StatusOK || people.Total != 1 || people.People[0].ID != p.ID {
		t.Fatalf("list people: %d %+v", code, people)
	}

	name := "Alice"
	var updated personDTO
	if code := ts.do(http.MethodPut, "/api/people/"+p.ID, map[string]any{"name": name, "birthDate": "1990-01-01"}, &updated); code != http.StatusOK ||
		updated.Name != name || updated.BirthDate == nil || *updated.BirthDate != "1990-01-01" {
		t.Fatalf("update person: %d %+v", code, updated)
	}
	if code := ts.do(http.MethodPut, "/api/people/"+p.ID, map[string]any{"birthDate": nil}, &updated); code != http.StatusOK ||
		updated.BirthDate != nil || updated.Name != name {
		t.Fatalf("clear birth date: %d %+v", code, updated)
	}

	var found []personDTO
	ts.do(http.MethodGet, "/api/search/person?name=ali", nil, &found)
	if len(found) != 1 || found[0].ID != p.ID {
		t.Errorf("search person: %+v", found)
	}

	var stats map[string]int
	if ts.do(http.MethodGet, "/api/people/"+p.ID+"/statistics", nil, &stats); stats["assets"] != 2 {
		t.Errorf("statistics: %v", stats)
	}

	var faces []assetFaceDTO
	ts.do(http.MethodGet, "/api/faces?id="+a.ID, nil, &faces)
	if len(faces) != 1 || faces[0].Person == nil || faces[0].Person.ID != p.ID || faces[0].BoundingBoxX2 != 40 {
		t.Errorf("faces: %+v", faces)
	}

	var asset assetDTO
	ts.do(http.MethodGet, "/api/assets/"+a.ID, nil, &asset)
	if len(asset.People) != 1 || asset.People[0].Name != name {
		t.Errorf("asset people: %+v", asset.People)
	}

	var buckets []timeBucketDTO
	ts.do(http.MethodGet, "/api/timeline/buckets?personId="+p.ID, nil, &buckets)
	if len(buckets) != 1 || buckets[0].Count != 2 {
		t.Errorf("person timeline: %+v", buckets)
	}

	ts.loginAs("b@example.com")
	if code := ts.do(http.MethodGet, "/api/people/"+p.ID, nil, nil); code != http.StatusBadRequest {
		t.Errorf("other user get person: %d", code)
	}
	if code := ts.do(http.MethodGet, "/api/faces?id="+a.ID, nil, nil); code != http.StatusBadRequest {
		t.Errorf("other user faces: %d", code)
	}
	ts.do(http.MethodGet, "/api/people", nil, &people)
	if people.Total != 0 {
		t.Errorf("other user sees %d people", people.Total)
	}
}

func TestMergeAndReassign(t *testing.T) {
	ts := newTestServer(t, nil)
	user := ts.loginAs("a@example.com")
	var a, b, c uploadResponse
	ts.upload("a.jpg", testJPEG(t, 10), "2024-01-01T00:00:00.000Z", &a)
	ts.upload("b.jpg", testJPEG(t, 20), "2024-01-02T00:00:00.000Z", &b)
	ts.upload("c.jpg", testJPEG(t, 30), "2024-01-03T00:00:00.000Z", &c)
	p1, _ := seedPerson(t, ts.store, user.ID, a.ID)
	p2, faces2 := seedPerson(t, ts.store, user.ID, b.ID, c.ID)

	var res []bulkIDResponse
	if code := ts.do(http.MethodPost, "/api/people/"+p1.ID+"/merge", map[string]any{"ids": []string{p2.ID}}, &res); code != http.StatusOK ||
		len(res) != 1 || !res[0].Success {
		t.Fatalf("merge: %d %+v", code, res)
	}
	if _, err := ts.store.PersonByID(context.Background(), p2.ID); err == nil {
		t.Error("merged person still exists")
	}
	if n, _ := ts.store.PersonAssetCount(context.Background(), p1.ID); n != 3 {
		t.Errorf("merged person has %d assets", n)
	}

	p3, err := ts.store.CreatePerson(context.Background(), user.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	var person personDTO
	if code := ts.do(http.MethodPut, "/api/faces/"+faces2[1].ID, map[string]string{"id": p3.ID}, &person); code != http.StatusOK || person.ID != p3.ID {
		t.Fatalf("reassign face: %d %+v", code, person)
	}
	if n, _ := ts.store.PersonAssetCount(context.Background(), p3.ID); n != 1 {
		t.Errorf("reassigned person has %d assets", n)
	}

	if code := ts.do(http.MethodDelete, "/api/people/"+p3.ID, nil, nil); code != http.StatusNoContent {
		t.Fatalf("delete person: %d", code)
	}
	if f, _ := ts.store.FaceByID(context.Background(), faces2[1].ID); f.PersonID != nil {
		t.Error("deleted person's face is still assigned")
	}
}

func TestPeopleSync(t *testing.T) {
	ts := newTestServer(t, nil)
	user := ts.loginAs("a@example.com")
	var a uploadResponse
	ts.upload("a.jpg", testJPEG(t, 10), "2024-01-01T00:00:00.000Z", &a)
	p, faces := seedPerson(t, ts.store, user.ID, a.ID)
	if err := ts.store.SetOCR(context.Background(), a.ID, user.ID, "test", []*store.OCRText{{Text: "hello", BoxScore: 0.9, TextScore: 0.95}}); err != nil {
		t.Fatal(err)
	}

	types := map[string]any{"types": []string{"AssetsV2", "PeopleV1", "AssetFacesV3", "AssetOcrV1"}}
	lines := ts.stream(types)
	got := lineTypes(lines)
	for _, want := range []string{"PersonV1", "AssetFaceV3", "AssetOcrV1"} {
		if !slices.Contains(got, want) {
			t.Errorf("stream missing %s: %v", want, got)
		}
	}
	for _, l := range lines {
		switch l.Type {
		case "PersonV1":
			if l.Data["id"] != p.ID || l.Data["faceAssetId"] != faces[0].ID {
				t.Errorf("person line: %v", l.Data)
			}
		case "AssetFaceV3":
			if l.Data["personId"] != p.ID || l.Data["isVisible"] != true {
				t.Errorf("face line: %v", l.Data)
			}
		case "AssetOcrV1":
			if l.Data["text"] != "hello" {
				t.Errorf("ocr line: %v", l.Data)
			}
		}
	}
	ts.ackAll(lines)

	if _, _, err := ts.store.SetFaces(context.Background(), a.ID, "test", nil); err != nil {
		t.Fatal(err)
	}
	if err := ts.store.SetOCR(context.Background(), a.ID, user.ID, "test", nil); err != nil {
		t.Fatal(err)
	}
	if code := ts.do(http.MethodDelete, "/api/people/"+p.ID, nil, nil); code != http.StatusNoContent {
		t.Fatalf("delete person: %d", code)
	}
	got = lineTypes(ts.stream(types))
	for _, want := range []string{"PersonDeleteV1", "AssetFaceDeleteV1", "AssetOcrDeleteV1"} {
		if !slices.Contains(got, want) {
			t.Errorf("stream missing %s: %v", want, got)
		}
	}
}

func TestMetadataSearchAndOCR(t *testing.T) {
	ts := newTestServer(t, nil)
	user := ts.loginAs("a@example.com")
	var a, b uploadResponse
	ts.upload("sign.jpg", testJPEG(t, 10), "2024-01-01T00:00:00.000Z", &a)
	ts.upload("other.jpg", testJPEG(t, 20), "2024-01-02T00:00:00.000Z", &b)
	if err := ts.store.SetOCR(context.Background(), a.ID, user.ID, "test", []*store.OCRText{{Text: "Kalverstraat 100%", BoxScore: 0.9, TextScore: 0.95}}); err != nil {
		t.Fatal(err)
	}

	var texts []ocrDTO
	if ts.do(http.MethodGet, "/api/assets/"+a.ID+"/ocr", nil, &texts); len(texts) != 1 || texts[0].Text != "Kalverstraat 100%" {
		t.Errorf("asset OCR: %+v", texts)
	}

	var res struct {
		Assets searchAssetsDTO `json:"assets"`
	}
	for _, body := range []map[string]any{
		{"ocr": "kalverstraat"},
		{"filter": map[string]any{"ocr": map[string]string{"matches": "100%"}}},
	} {
		if code := ts.do(http.MethodPost, "/api/search/metadata", body, &res); code != http.StatusOK || res.Assets.Count != 1 || res.Assets.Items[0].ID != a.ID {
			t.Errorf("search %v: %d %+v", body, code, res.Assets)
		}
	}
	// A literal % must not act as a wildcard.
	ts.do(http.MethodPost, "/api/search/metadata", map[string]any{"ocr": "%"}, &res)
	if res.Assets.Count != 1 {
		t.Errorf("search for %%: %d results", res.Assets.Count)
	}

	ts.do(http.MethodPost, "/api/search/metadata", map[string]any{"size": 1}, &res)
	if res.Assets.Count != 1 || res.Assets.Items[0].ID != b.ID || res.Assets.NextCursor == nil {
		t.Fatalf("first page: %+v", res.Assets)
	}
	ts.do(http.MethodPost, "/api/search/metadata", map[string]any{"size": 1, "cursor": *res.Assets.NextCursor}, &res)
	if res.Assets.Count != 1 || res.Assets.Items[0].ID != a.ID || res.Assets.NextCursor != nil {
		t.Errorf("second page: %+v", res.Assets)
	}

	if code := ts.do(http.MethodPost, "/api/search/smart", map[string]any{"query": "a dog"}, nil); code != http.StatusBadRequest {
		t.Errorf("smart search without ML: %d", code)
	}
}

func TestDuplicates(t *testing.T) {
	ts := newTestServer(t, nil)
	user := ts.loginAs("a@example.com")
	var a, b, c uploadResponse
	ts.upload("a.jpg", testJPEG(t, 10), "2024-01-01T00:00:00.000Z", &a)
	ts.upload("b.jpg", testJPEG(t, 20), "2024-01-02T00:00:00.000Z", &b)
	ts.upload("c.jpg", testJPEG(t, 30), "2024-01-03T00:00:00.000Z", &c)
	ctx := context.Background()
	g1, err := ts.store.SetDuplicateGroup(ctx, user.ID, []string{a.ID, b.ID})
	if err != nil {
		t.Fatal(err)
	}
	if g2, err := ts.store.SetDuplicateGroup(ctx, user.ID, []string{c.ID, b.ID}); err != nil || g2 != g1 {
		t.Fatalf("second group %s, want %s: %v", g2, g1, err)
	}

	var groups []duplicateDTO
	ts.do(http.MethodGet, "/api/duplicates", nil, &groups)
	if len(groups) != 1 || len(groups[0].Assets) != 3 || len(groups[0].SuggestedKeepAssetIDs) != 1 {
		t.Fatalf("duplicates: %+v", groups)
	}

	var res []bulkIDResponse
	ts.do(http.MethodPost, "/api/duplicates/resolve", map[string]any{"groups": []map[string]any{
		{"duplicateId": g1, "keepAssetIds": []string{a.ID}, "trashAssetIds": []string{b.ID, c.ID}},
	}}, &res)
	if len(res) != 1 || !res[0].Success {
		t.Fatalf("resolve: %+v", res)
	}
	trashed, _ := ts.store.AssetByID(ctx, b.ID)
	if trashed.DeletedAt == nil || trashed.DuplicateID != nil {
		t.Errorf("resolved duplicate: deleted %v, group %v", trashed.DeletedAt, trashed.DuplicateID)
	}
	ts.do(http.MethodGet, "/api/duplicates", nil, &groups)
	if len(groups) != 0 {
		t.Errorf("groups remain after resolving: %+v", groups)
	}
}

func TestAnalysisStatusDisabled(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.loginAs("a@example.com")
	var st struct {
		Enabled bool              `json:"enabled"`
		Models  map[string]string `json:"models"`
	}
	if code := ts.do(http.MethodGet, "/api/server/analysis", nil, &st); code != http.StatusOK || st.Enabled || len(st.Models) != 3 {
		t.Fatalf("analysis status: %d %+v", code, st)
	}
}

func TestManualFaces(t *testing.T) {
	ts := newTestServer(t, nil)
	user := ts.loginAs("a@example.com")
	var a, b uploadResponse
	ts.upload("a.jpg", testJPEG(t, 10), "2024-01-01T00:00:00.000Z", &a)
	ts.upload("b.jpg", testJPEG(t, 20), "2024-01-02T00:00:00.000Z", &b)
	p, _ := seedPerson(t, ts.store, user.ID, a.ID)

	body := map[string]any{"assetId": b.ID, "personId": p.ID, "imageWidth": 100, "imageHeight": 80,
		"x": 5, "y": 6, "width": 20, "height": 30}
	if code := ts.do(http.MethodPost, "/api/faces", body, nil); code != http.StatusCreated {
		t.Fatalf("create face: %d", code)
	}
	body["x"] = 90
	if code := ts.do(http.MethodPost, "/api/faces", body, nil); code != http.StatusBadRequest {
		t.Errorf("out of bounds face: %d", code)
	}

	var faces []assetFaceDTO
	ts.do(http.MethodGet, "/api/faces?id="+b.ID, nil, &faces)
	if len(faces) != 1 || faces[0].SourceType != store.SourceManual || faces[0].Person == nil || faces[0].Person.ID != p.ID ||
		faces[0].BoundingBoxX1 != 5 || faces[0].BoundingBoxY2 != 36 {
		t.Fatalf("faces after create: %+v", faces)
	}
	var stats map[string]int
	if ts.do(http.MethodGet, "/api/people/"+p.ID+"/statistics", nil, &stats); stats["assets"] != 2 {
		t.Errorf("statistics: %v", stats)
	}

	// Re-analysis must not remove manual faces.
	if _, _, err := ts.store.SetFaces(context.Background(), b.ID, "test", nil); err != nil {
		t.Fatal(err)
	}
	ts.do(http.MethodGet, "/api/faces?id="+b.ID, nil, &faces)
	if len(faces) != 1 {
		t.Fatalf("faces after re-analysis: %+v", faces)
	}

	if code := ts.do(http.MethodDelete, "/api/faces/"+faces[0].ID, map[string]bool{"force": true}, nil); code != http.StatusNoContent {
		t.Fatalf("delete face: %d", code)
	}
	if code := ts.do(http.MethodDelete, "/api/faces/"+faces[0].ID, map[string]bool{"force": true}, nil); code != http.StatusBadRequest {
		t.Errorf("delete missing face: %d", code)
	}
	ts.do(http.MethodGet, "/api/faces?id="+b.ID, nil, &faces)
	if len(faces) != 0 {
		t.Errorf("faces after delete: %+v", faces)
	}

	ts.loginAs("b@example.com")
	body["x"] = 5
	if code := ts.do(http.MethodPost, "/api/faces", body, nil); code != http.StatusBadRequest {
		t.Errorf("create face on another user's asset: %d", code)
	}
}
