package api

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"g5d.dev/fotomi/internal/analysis"
	"g5d.dev/fotomi/internal/store"
)

type searchFilterDTO struct {
	PersonIDs *struct {
		All  []string `json:"all"`
		Any  []string `json:"any"`
		None []string `json:"none"`
	} `json:"personIds"`
	OCR *struct {
		Matches string `json:"matches"`
	} `json:"ocr"`
	IsFavorite *struct {
		Eq bool `json:"eq"`
	} `json:"isFavorite"`
	Type *struct {
		Eq string `json:"eq"`
	} `json:"type"`
	Visibility *struct {
		Eq string `json:"eq"`
	} `json:"visibility"`
	OriginalFileName *struct {
		Eq   string `json:"eq"`
		Like string `json:"like"`
	} `json:"originalFileName"`
	TakenAt *struct {
		Gt  string `json:"gt"`
		Gte string `json:"gte"`
		Lt  string `json:"lt"`
		Lte string `json:"lte"`
	} `json:"takenAt"`
	Make *struct {
		Eq string `json:"eq"`
	} `json:"make"`
	Model *struct {
		Eq string `json:"eq"`
	} `json:"model"`
	City *struct {
		Eq string `json:"eq"`
	} `json:"city"`
	State *struct {
		Eq string `json:"eq"`
	} `json:"state"`
	Country *struct {
		Eq string `json:"eq"`
	} `json:"country"`
	AlbumIDs *struct {
		All []string `json:"all"`
		Any []string `json:"any"`
	} `json:"albumIds"`
}

type searchRequest struct {
	Query            string           `json:"query"`
	QueryAssetID     string           `json:"queryAssetId"`
	Page             int              `json:"page"`
	Size             int              `json:"size"`
	Cursor           string           `json:"cursor"`
	Filter           *searchFilterDTO `json:"filter"`
	IsFavorite       *bool            `json:"isFavorite"`
	Type             string           `json:"type"`
	Visibility       string           `json:"visibility"`
	WithDeleted      bool             `json:"withDeleted"`
	PersonIDs        []string         `json:"personIds"`
	OCR              string           `json:"ocr"`
	OriginalFileName string           `json:"originalFileName"`
	TakenAfter       string           `json:"takenAfter"`
	TakenBefore      string           `json:"takenBefore"`
	Make             string           `json:"make"`
	Model            string           `json:"model"`
	City             string           `json:"city"`
	State            string           `json:"state"`
	Country          string           `json:"country"`
	AlbumIDs         []string         `json:"albumIds"`
	Order            string           `json:"order"`
	OrderBy          *struct {
		Direction string `json:"direction"`
	} `json:"orderBy"`
}

var errUnsupportedFilter = errors.New("personIds.any, personIds.none and albumIds.any are not supported")

func (req *searchRequest) filter(owner string) (store.SearchFilter, error) {
	f := store.SearchFilter{
		OwnerID:     owner,
		Visibility:  req.Visibility,
		WithDeleted: req.WithDeleted,
		IsFavorite:  req.IsFavorite,
		Type:        req.Type,
		PersonIDs:   req.PersonIDs,
		Text:        strings.TrimSpace(req.OCR),
		Filename:    req.OriginalFileName,
		Make:        req.Make,
		Model:       req.Model,
		City:        req.City,
		State:       req.State,
		Country:     req.Country,
		AlbumIDs:    req.AlbumIDs,
	}
	parse := func(s string) *time.Time {
		if t, ok := parseTimeField(s); ok {
			return &t
		}
		return nil
	}
	f.TakenAfter, f.TakenBefore = parse(req.TakenAfter), parse(req.TakenBefore)

	if ff := req.Filter; ff != nil {
		if ff.PersonIDs != nil {
			if len(ff.PersonIDs.Any) > 1 || len(ff.PersonIDs.None) > 0 {
				return f, errUnsupportedFilter
			}
			f.PersonIDs = append(append(f.PersonIDs, ff.PersonIDs.All...), ff.PersonIDs.Any...)
		}
		if ff.OCR != nil {
			f.Text = strings.TrimSpace(ff.OCR.Matches)
		}
		if ff.IsFavorite != nil {
			f.IsFavorite = &ff.IsFavorite.Eq
		}
		if ff.Type != nil {
			f.Type = ff.Type.Eq
		}
		if ff.Visibility != nil {
			f.Visibility = ff.Visibility.Eq
		}
		if ff.OriginalFileName != nil {
			f.Filename = strings.Trim(ff.OriginalFileName.Eq+ff.OriginalFileName.Like, "%")
		}
		if ff.TakenAt != nil {
			if t := parse(ff.TakenAt.Gte + ff.TakenAt.Gt); t != nil {
				f.TakenAfter = t
			}
			if t := parse(ff.TakenAt.Lte + ff.TakenAt.Lt); t != nil {
				f.TakenBefore = t
			}
		}
		if ff.Make != nil {
			f.Make = ff.Make.Eq
		}
		if ff.Model != nil {
			f.Model = ff.Model.Eq
		}
		if ff.City != nil {
			f.City = ff.City.Eq
		}
		if ff.State != nil {
			f.State = ff.State.Eq
		}
		if ff.Country != nil {
			f.Country = ff.Country.Eq
		}
		if ff.AlbumIDs != nil {
			if len(ff.AlbumIDs.Any) > 1 {
				return f, errUnsupportedFilter
			}
			f.AlbumIDs = append(append(f.AlbumIDs, ff.AlbumIDs.All...), ff.AlbumIDs.Any...)
		}
	}
	return f, nil
}

func (req *searchRequest) pageBounds(defaultSize int) (offset, size int) {
	size = defaultSize
	if req.Size > 0 {
		size = min(req.Size, 1000)
	}
	if n, err := strconv.Atoi(req.Cursor); err == nil && n > 0 {
		return n, size
	}
	return max(req.Page-1, 0) * size, size
}

type searchAssetsDTO struct {
	Total      int        `json:"total"`
	Count      int        `json:"count"`
	Items      []assetDTO `json:"items"`
	Facets     []any      `json:"facets"`
	NextPage   *string    `json:"nextPage"`
	NextCursor *string    `json:"nextCursor"`
}

func writeSearchResults(w http.ResponseWriter, assets []*store.Asset, offset, size int, page int) {
	more := len(assets) > size
	if more {
		assets = assets[:size]
	}
	res := searchAssetsDTO{Total: len(assets), Count: len(assets), Items: make([]assetDTO, len(assets)), Facets: []any{}}
	for i, a := range assets {
		res.Items[i] = toAssetDTO(a)
	}
	if more {
		next := strconv.Itoa(max(page, 1) + 1)
		cursor := strconv.Itoa(offset + size)
		res.NextPage, res.NextCursor = &next, &cursor
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"albums": map[string]any{"total": 0, "count": 0, "items": []any{}, "facets": []any{}},
		"assets": res,
	})
}

func (s *Server) smartSearch(w http.ResponseWriter, r *http.Request) {
	var req searchRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	owner := auth(r).user.ID
	f, err := req.filter(owner)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	offset, size := req.pageBounds(100)
	if req.Query == "" && req.QueryAssetID == "" {
		assets, err := s.store.SearchAssets(r.Context(), f, false, offset, size+1)
		if err != nil {
			internalError(w, r, err)
			return
		}
		writeSearchResults(w, assets, offset, size, req.Page)
		return
	}
	if s.analysis == nil {
		writeError(w, http.StatusBadRequest, "Smart search is not enabled")
		return
	}

	var matches []analysis.Match
	if req.QueryAssetID != "" {
		if a, err := s.store.AssetByID(r.Context(), req.QueryAssetID); err != nil || a.OwnerID != owner {
			writeError(w, http.StatusBadRequest, "Asset not found")
			return
		}
		matches, err = s.analysis.SearchSimilar(owner, req.QueryAssetID)
	} else {
		matches, err = s.analysis.SearchText(owner, req.Query)
	}
	if errors.Is(err, analysis.ErrUnavailable) {
		writeError(w, http.StatusServiceUnavailable, "Smart search is not available yet")
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}

	// Filter ranked results in batches until there are enough to fill the page and detect a next page.
	var ids []string
	for chunk := range slices.Chunk(matches, 500) {
		batch := make([]string, len(chunk))
		for i, m := range chunk {
			batch[i] = m.ID
		}
		kept, err := s.store.FilterAssetIDs(r.Context(), f, batch)
		if err != nil {
			internalError(w, r, err)
			return
		}
		ids = append(ids, kept...)
		if len(ids) > offset+size {
			break
		}
	}
	ids = ids[min(offset, len(ids)):min(offset+size+1, len(ids))]
	assets, err := s.store.AssetsByIDs(r.Context(), ids)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeSearchResults(w, assets, offset, size, req.Page)
}

func (s *Server) metadataSearch(w http.ResponseWriter, r *http.Request) {
	var req searchRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	f, err := req.filter(auth(r).user.ID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	offset, size := req.pageBounds(250)
	ascending := req.Order == "asc" || (req.OrderBy != nil && req.OrderBy.Direction == "asc")
	assets, err := s.store.SearchAssets(r.Context(), f, ascending, offset, size+1)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeSearchResults(w, assets, offset, size, req.Page)
}

type ocrDTO struct {
	ID        string  `json:"id"`
	AssetID   string  `json:"assetId"`
	X1        float64 `json:"x1"`
	Y1        float64 `json:"y1"`
	X2        float64 `json:"x2"`
	Y2        float64 `json:"y2"`
	X3        float64 `json:"x3"`
	Y3        float64 `json:"y3"`
	X4        float64 `json:"x4"`
	Y4        float64 `json:"y4"`
	BoxScore  float64 `json:"boxScore"`
	TextScore float64 `json:"textScore"`
	Text      string  `json:"text"`
}

func toOCRDTO(t *store.OCRText) ocrDTO {
	return ocrDTO{
		ID: t.ID, AssetID: t.AssetID,
		X1: t.X[0], Y1: t.Y[0], X2: t.X[1], Y2: t.Y[1], X3: t.X[2], Y3: t.Y[2], X4: t.X[3], Y4: t.Y[3],
		BoxScore: t.BoxScore, TextScore: t.TextScore, Text: t.Text,
	}
}

func (s *Server) assetOCR(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ownedAsset(w, r)
	if !ok {
		return
	}
	texts, err := s.store.OCRForAsset(r.Context(), a.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	res := make([]ocrDTO, len(texts))
	for i, t := range texts {
		res[i] = toOCRDTO(t)
	}
	writeJSON(w, http.StatusOK, res)
}

type duplicateDTO struct {
	DuplicateID           string     `json:"duplicateId"`
	Assets                []assetDTO `json:"assets"`
	SuggestedKeepAssetIDs []string   `json:"suggestedKeepAssetIds"`
}

func (s *Server) listDuplicates(w http.ResponseWriter, r *http.Request) {
	groups, err := s.store.DuplicateGroups(r.Context(), auth(r).user.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	res := make([]duplicateDTO, 0, len(groups))
	for id, assets := range groups {
		dto := duplicateDTO{DuplicateID: id, Assets: make([]assetDTO, len(assets))}
		for i, a := range assets {
			dto.Assets[i] = toAssetDTO(a)
		}
		dto.SuggestedKeepAssetIDs = []string{suggestKeep(assets).ID}
		res = append(res, dto)
	}
	slices.SortFunc(res, func(a, b duplicateDTO) int { return strings.Compare(a.DuplicateID, b.DuplicateID) })
	writeJSON(w, http.StatusOK, res)
}

// suggestKeep picks the asset with the most pixels, then the largest file.
func suggestKeep(assets []*store.Asset) *store.Asset {
	pixels := func(a *store.Asset) int {
		if a.Width == nil || a.Height == nil {
			return 0
		}
		return *a.Width * *a.Height
	}
	return slices.MaxFunc(assets, func(a, b *store.Asset) int {
		if d := pixels(a) - pixels(b); d != 0 {
			return d
		}
		switch {
		case a.FileSize > b.FileSize:
			return 1
		case a.FileSize < b.FileSize:
			return -1
		}
		return 0
	})
}

func (s *Server) deleteDuplicate(w http.ResponseWriter, r *http.Request) {
	if err := s.store.ClearDuplicateGroups(r.Context(), auth(r).user.ID, []string{r.PathValue("id")}); err != nil {
		internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteDuplicates(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.store.ClearDuplicateGroups(r.Context(), auth(r).user.ID, req.IDs); err != nil {
		internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) resolveDuplicates(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Groups []struct {
			DuplicateID   string   `json:"duplicateId"`
			KeepAssetIDs  []string `json:"keepAssetIds"`
			TrashAssetIDs []string `json:"trashAssetIds"`
		} `json:"groups"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	owner := auth(r).user.ID
	groups, err := s.store.DuplicateGroups(r.Context(), owner)
	if err != nil {
		internalError(w, r, err)
		return
	}
	res := make([]bulkIDResponse, 0, len(req.Groups))
	for _, g := range req.Groups {
		members, ok := groups[g.DuplicateID]
		if !ok {
			res = append(res, bulkIDResponse{ID: g.DuplicateID, Error: "not_found"})
			continue
		}
		inGroup := func(id string) bool {
			return slices.ContainsFunc(members, func(a *store.Asset) bool { return a.ID == id })
		}
		if !all(g.TrashAssetIDs, inGroup) || !all(g.KeepAssetIDs, inGroup) {
			res = append(res, bulkIDResponse{ID: g.DuplicateID, Error: "validation"})
			continue
		}
		if len(g.TrashAssetIDs) > 0 {
			if err := s.store.TrashAssets(r.Context(), owner, g.TrashAssetIDs); err != nil {
				internalError(w, r, err)
				return
			}
			s.sockets.Emit(owner, "on_asset_trash", g.TrashAssetIDs)
		}
		if err := s.store.ClearDuplicateGroups(r.Context(), owner, []string{g.DuplicateID}); err != nil {
			internalError(w, r, err)
			return
		}
		res = append(res, bulkIDResponse{ID: g.DuplicateID, Success: true})
	}
	writeJSON(w, http.StatusOK, res)
}

func all[T any](items []T, fn func(T) bool) bool {
	for _, i := range items {
		if !fn(i) {
			return false
		}
	}
	return true
}
