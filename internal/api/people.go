package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"g5d.dev/fotomi/internal/store"
)

type personDTO struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	BirthDate     *string `json:"birthDate"`
	ThumbnailPath string  `json:"thumbnailPath"`
	IsHidden      bool    `json:"isHidden"`
	IsFavorite    bool    `json:"isFavorite"`
	UpdatedAt     string  `json:"updatedAt"`
	Color         *string `json:"color,omitempty"`
	OtherPeople   []any   `json:"otherPeople"`
	SharedBy      []any   `json:"sharedBy"`
	SharedWith    []any   `json:"sharedWith"`
}

func toPersonDTO(p *store.Person) personDTO {
	return personDTO{
		ID:            p.ID,
		Name:          p.Name,
		BirthDate:     p.BirthDate,
		ThumbnailPath: p.ThumbnailPath,
		IsHidden:      p.IsHidden,
		IsFavorite:    p.IsFavorite,
		UpdatedAt:     formatJSONTime(p.UpdatedAt),
		Color:         p.Color,
		OtherPeople:   []any{},
		SharedBy:      []any{},
		SharedWith:    []any{},
	}
}

func (s *Server) minFaces() int {
	if s.analysis == nil {
		return 1
	}
	return s.analysis.MinFaces()
}

// ownedPerson writes an error response if the person is not the user's.
func (s *Server) ownedPerson(w http.ResponseWriter, r *http.Request, id string) (*store.Person, bool) {
	p, err := s.store.PersonByID(r.Context(), id)
	if err != nil {
		notFoundOr(w, r, err, "Person not found")
		return nil, false
	}
	if p.OwnerID != auth(r).user.ID {
		writeError(w, http.StatusBadRequest, "Person not found")
		return nil, false
	}
	return p, true
}

func (s *Server) listPeople(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	withHidden, _ := strconv.ParseBool(q.Get("withHidden"))
	people, err := s.store.People(r.Context(), store.PeopleFilter{
		OwnerID:    auth(r).user.ID,
		WithHidden: true,
		MinFaces:   s.minFaces(),
	})
	if err != nil {
		internalError(w, r, err)
		return
	}
	hidden := 0
	visible := make([]*store.Person, 0, len(people))
	for _, p := range people {
		if p.IsHidden {
			hidden++
			if !withHidden {
				continue
			}
		}
		visible = append(visible, p)
	}

	page, size := 1, 500
	if v, err := strconv.Atoi(q.Get("page")); err == nil && v > 0 {
		page = v
	}
	if v, err := strconv.Atoi(q.Get("size")); err == nil && v > 0 {
		size = min(v, 1000)
	}
	start := min((page-1)*size, len(visible))
	end := min(start+size, len(visible))
	dtos := make([]personDTO, 0, end-start)
	for _, p := range visible[start:end] {
		dtos = append(dtos, toPersonDTO(p))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"total":       len(people),
		"hidden":      hidden,
		"people":      dtos,
		"hasNextPage": end < len(visible),
	})
}

func (s *Server) searchPeople(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	withHidden, _ := strconv.ParseBool(q.Get("withHidden"))
	people, err := s.store.People(r.Context(), store.PeopleFilter{
		OwnerID:    auth(r).user.ID,
		WithHidden: withHidden,
		Name:       q.Get("name"),
		MinFaces:   1,
	})
	if err != nil {
		internalError(w, r, err)
		return
	}
	dtos := []personDTO{}
	for _, p := range people {
		if p.Name != "" {
			dtos = append(dtos, toPersonDTO(p))
		}
	}
	writeJSON(w, http.StatusOK, dtos)
}

func (s *Server) getPerson(w http.ResponseWriter, r *http.Request) {
	p, ok := s.ownedPerson(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, toPersonDTO(p))
}

// Nullable fields distinguish absent from null.
type personUpdateRequest struct {
	ID                 string          `json:"id"`
	Name               *string         `json:"name"`
	BirthDate          json.RawMessage `json:"birthDate"`
	Color              json.RawMessage `json:"color"`
	IsHidden           *bool           `json:"isHidden"`
	IsFavorite         *bool           `json:"isFavorite"`
	FeatureFaceAssetID *string         `json:"featureFaceAssetId"`
}

func nullableString(raw json.RawMessage) (**string, error) {
	if raw == nil {
		return nil, nil
	}
	var v *string
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

var errFeatureFace = errors.New("the person does not appear in that asset")

// applyPersonUpdate regenerates the thumbnail if the feature face changed.
func (s *Server) applyPersonUpdate(r *http.Request, p *store.Person, req personUpdateRequest) error {
	u := store.PersonUpdate{Name: req.Name, IsHidden: req.IsHidden, IsFavorite: req.IsFavorite}
	var err error
	if u.BirthDate, err = nullableString(req.BirthDate); err != nil {
		return err
	}
	if u.Color, err = nullableString(req.Color); err != nil {
		return err
	}
	if req.FeatureFaceAssetID != nil {
		face, err := s.store.PersonFaceOnAsset(r.Context(), p.ID, *req.FeatureFaceAssetID)
		if errors.Is(err, store.ErrNotFound) {
			return errFeatureFace
		}
		if err != nil {
			return err
		}
		u.FaceID = &face.ID
	}
	if err := s.store.UpdatePerson(r.Context(), p.ID, u); err != nil {
		return err
	}
	if u.FaceID != nil && s.analysis != nil {
		updated, err := s.store.PersonByID(r.Context(), p.ID)
		if err != nil {
			return err
		}
		if _, err := s.analysis.PersonThumbnail(r.Context(), updated); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) updatePerson(w http.ResponseWriter, r *http.Request) {
	p, ok := s.ownedPerson(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	var req personUpdateRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.applyPersonUpdate(r, p, req); err != nil {
		if errors.Is(err, errFeatureFace) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if _, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
			writeError(w, http.StatusBadRequest, "Invalid request body")
			return
		}
		internalError(w, r, err)
		return
	}
	p, err := s.store.PersonByID(r.Context(), p.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toPersonDTO(p))
}

type bulkIDResponse struct {
	ID      string `json:"id"`
	Success bool   `json:"success"`
	Error   string `json:"error,omitempty"`
}

func (s *Server) updatePeople(w http.ResponseWriter, r *http.Request) {
	var req struct {
		People []personUpdateRequest `json:"people"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	res := make([]bulkIDResponse, 0, len(req.People))
	for _, item := range req.People {
		p, err := s.store.PersonByID(r.Context(), item.ID)
		if err != nil || p.OwnerID != auth(r).user.ID {
			res = append(res, bulkIDResponse{ID: item.ID, Error: "not_found"})
			continue
		}
		if err := s.applyPersonUpdate(r, p, item); err != nil {
			res = append(res, bulkIDResponse{ID: item.ID, Error: "unknown"})
			continue
		}
		res = append(res, bulkIDResponse{ID: item.ID, Success: true})
	}
	s.peopleChanged()
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) createPerson(w http.ResponseWriter, r *http.Request) {
	var req personUpdateRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	p, err := s.store.CreatePerson(r.Context(), auth(r).user.ID, nil)
	if err != nil {
		internalError(w, r, err)
		return
	}
	req.FeatureFaceAssetID = nil
	if err := s.applyPersonUpdate(r, p, req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if p, err = s.store.PersonByID(r.Context(), p.ID); err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, toPersonDTO(p))
}

func (s *Server) removePeople(r *http.Request, ids []string) error {
	var people []*store.Person
	for _, id := range ids {
		if p, err := s.store.PersonByID(r.Context(), id); err == nil && p.OwnerID == auth(r).user.ID {
			people = append(people, p)
		}
	}
	if err := s.store.DeletePeople(r.Context(), auth(r).user.ID, ids); err != nil {
		return err
	}
	if s.analysis != nil {
		s.analysis.RemovePersonThumbnails(people)
	}
	return nil
}

func (s *Server) deletePerson(w http.ResponseWriter, r *http.Request) {
	p, ok := s.ownedPerson(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	if err := s.removePeople(r, []string{p.ID}); err != nil {
		internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deletePeople(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.removePeople(r, req.IDs); err != nil {
		internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) personStatistics(w http.ResponseWriter, r *http.Request) {
	p, ok := s.ownedPerson(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	n, err := s.store.PersonAssetCount(r.Context(), p.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"assets": n})
}

func (s *Server) personThumbnail(w http.ResponseWriter, r *http.Request) {
	p, ok := s.ownedPerson(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	if s.analysis == nil {
		s.notFound(w, r)
		return
	}
	path, err := s.analysis.PersonThumbnail(r.Context(), p)
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r)
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	s.serveFile(w, r, path, "image/jpeg", "")
}

func (s *Server) mergePeople(w http.ResponseWriter, r *http.Request) {
	target, ok := s.ownedPerson(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	var req struct {
		IDs []string `json:"ids"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	res := make([]bulkIDResponse, 0, len(req.IDs))
	var sources []*store.Person
	for _, id := range req.IDs {
		p, err := s.store.PersonByID(r.Context(), id)
		switch {
		case err != nil || p.OwnerID != auth(r).user.ID:
			res = append(res, bulkIDResponse{ID: id, Error: "not_found"})
		case id == target.ID:
			res = append(res, bulkIDResponse{ID: id, Error: "duplicate"})
		default:
			sources = append(sources, p)
			res = append(res, bulkIDResponse{ID: id, Success: true})
		}
	}
	ids := make([]string, len(sources))
	for i, p := range sources {
		ids[i] = p.ID
	}
	if err := s.store.MergePeople(r.Context(), auth(r).user.ID, target.ID, ids); err != nil {
		internalError(w, r, err)
		return
	}
	if s.analysis != nil {
		s.analysis.RemovePersonThumbnails(sources)
	}
	s.peopleChanged()
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) reassignFaces(w http.ResponseWriter, r *http.Request) {
	target, ok := s.ownedPerson(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	var req struct {
		Data []struct {
			AssetID  string `json:"assetId"`
			PersonID string `json:"personId"`
		} `json:"data"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	var faces []string
	for _, item := range req.Data {
		face, err := s.store.PersonFaceOnAsset(r.Context(), item.PersonID, item.AssetID)
		if err != nil || face.OwnerID != auth(r).user.ID {
			continue
		}
		faces = append(faces, face.ID)
	}
	if err := s.store.AssignFaces(r.Context(), auth(r).user.ID, faces, &target.ID); err != nil {
		internalError(w, r, err)
		return
	}
	s.peopleChanged()
	target, err := s.store.PersonByID(r.Context(), target.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, []personDTO{toPersonDTO(target)})
}

func (s *Server) reassignFace(w http.ResponseWriter, r *http.Request) {
	face, err := s.store.FaceByID(r.Context(), r.PathValue("id"))
	if err != nil || face.OwnerID != auth(r).user.ID {
		writeError(w, http.StatusBadRequest, "Face not found")
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	target, ok := s.ownedPerson(w, r, req.ID)
	if !ok {
		return
	}
	if err := s.store.AssignFaces(r.Context(), auth(r).user.ID, []string{face.ID}, &target.ID); err != nil {
		internalError(w, r, err)
		return
	}
	s.peopleChanged()
	writeJSON(w, http.StatusOK, toPersonDTO(target))
}

func (s *Server) createFace(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AssetID     string `json:"assetId"`
		PersonID    string `json:"personId"`
		ImageWidth  int    `json:"imageWidth"`
		ImageHeight int    `json:"imageHeight"`
		X           int    `json:"x"`
		Y           int    `json:"y"`
		Width       int    `json:"width"`
		Height      int    `json:"height"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.ImageWidth <= 0 || req.ImageHeight <= 0 || req.Width <= 0 || req.Height <= 0 || req.X < 0 || req.Y < 0 ||
		req.X+req.Width > req.ImageWidth || req.Y+req.Height > req.ImageHeight {
		writeError(w, http.StatusBadRequest, "Invalid face box")
		return
	}
	user := auth(r).user
	a, err := s.store.AssetByID(r.Context(), req.AssetID)
	if err != nil || a.OwnerID != user.ID {
		writeError(w, http.StatusBadRequest, "Asset not found")
		return
	}
	p, ok := s.ownedPerson(w, r, req.PersonID)
	if !ok {
		return
	}
	f := &store.AssetFace{
		AssetID:     a.ID,
		OwnerID:     user.ID,
		PersonID:    &p.ID,
		ImageWidth:  req.ImageWidth,
		ImageHeight: req.ImageHeight,
		X1:          req.X,
		Y1:          req.Y,
		X2:          req.X + req.Width,
		Y2:          req.Y + req.Height,
	}
	if err := s.store.AddManualFace(r.Context(), f); err != nil {
		internalError(w, r, err)
		return
	}
	s.peopleChanged()
	w.WriteHeader(http.StatusCreated)
}

func (s *Server) deleteFace(w http.ResponseWriter, r *http.Request) {
	// The body's force flag is accepted but ignored; faces are always deleted outright.
	if r.ContentLength != 0 {
		var req struct {
			Force bool `json:"force"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
	}
	if _, err := s.store.DeleteFace(r.Context(), auth(r).user.ID, r.PathValue("id")); err != nil {
		notFoundOr(w, r, err, "Face not found")
		return
	}
	s.peopleChanged()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) peopleChanged() {
	if s.analysis != nil {
		s.analysis.PeopleChanged()
	}
}

type assetFaceDTO struct {
	ID            string     `json:"id"`
	ImageWidth    int        `json:"imageWidth"`
	ImageHeight   int        `json:"imageHeight"`
	BoundingBoxX1 int        `json:"boundingBoxX1"`
	BoundingBoxY1 int        `json:"boundingBoxY1"`
	BoundingBoxX2 int        `json:"boundingBoxX2"`
	BoundingBoxY2 int        `json:"boundingBoxY2"`
	Person        *personDTO `json:"person"`
	SourceType    string     `json:"sourceType"`
}

func (s *Server) assetFaces(w http.ResponseWriter, r *http.Request) {
	a, err := s.store.AssetByID(r.Context(), r.URL.Query().Get("id"))
	if err != nil || a.OwnerID != auth(r).user.ID {
		writeError(w, http.StatusBadRequest, "Asset not found")
		return
	}
	faces, err := s.store.FacesForAsset(r.Context(), a.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	people := map[string]*personDTO{}
	res := make([]assetFaceDTO, 0, len(faces))
	for _, f := range faces {
		dto := assetFaceDTO{
			ID:            f.ID,
			ImageWidth:    f.ImageWidth,
			ImageHeight:   f.ImageHeight,
			BoundingBoxX1: f.X1,
			BoundingBoxY1: f.Y1,
			BoundingBoxX2: f.X2,
			BoundingBoxY2: f.Y2,
			SourceType:    f.SourceType,
		}
		if f.PersonID != nil {
			if _, ok := people[*f.PersonID]; !ok {
				if p, err := s.store.PersonByID(r.Context(), *f.PersonID); err == nil {
					d := toPersonDTO(p)
					people[p.ID] = &d
				}
			}
			dto.Person = people[*f.PersonID]
		}
		res = append(res, dto)
	}
	writeJSON(w, http.StatusOK, res)
}
