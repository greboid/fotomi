package api

import (
	"encoding/base64"
	"net/http"
	"strconv"
	"time"

	"g5d.dev/fotomi/internal/store"
)

func timelineFilter(w http.ResponseWriter, r *http.Request) (store.TimelineFilter, bool) {
	q := r.URL.Query()
	f := store.TimelineFilter{
		OwnerID:    auth(r).user.ID,
		Visibility: q.Get("visibility"),
		Descending: q.Get("order") != "asc",
	}
	if userID := q.Get("userId"); userID != "" && userID != f.OwnerID {
		writeError(w, http.StatusForbidden, "Viewing other users' timelines is not supported")
		return f, false
	}
	f.PersonID = q.Get("personId")
	f.AlbumID = q.Get("albumId")
	for _, unsupported := range []string{"tagId", "key", "slug"} {
		if q.Has(unsupported) {
			writeError(w, http.StatusBadRequest, unsupported+" is not supported")
			return f, false
		}
	}
	if v := q.Get("isFavorite"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "isFavorite must be a boolean")
			return f, false
		}
		f.IsFavorite = &b
	}
	if v := q.Get("isTrashed"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "isTrashed must be a boolean")
			return f, false
		}
		f.IsTrashed = b
	}
	return f, true
}

type timeBucketDTO struct {
	TimeBucket string `json:"timeBucket"`
	Count      int    `json:"count"`
}

func (s *Server) timeBuckets(w http.ResponseWriter, r *http.Request) {
	f, ok := timelineFilter(w, r)
	if !ok {
		return
	}
	buckets, err := s.store.TimeBuckets(r.Context(), f)
	if err != nil {
		internalError(w, r, err)
		return
	}
	res := make([]timeBucketDTO, len(buckets))
	for i, b := range buckets {
		res[i] = timeBucketDTO{TimeBucket: b.Start, Count: b.Count}
	}
	writeJSON(w, http.StatusOK, res)
}

type timeBucketAssetsDTO struct {
	ID               []string   `json:"id"`
	OwnerID          []string   `json:"ownerId"`
	Ratio            []float64  `json:"ratio"`
	IsFavorite       []bool     `json:"isFavorite"`
	Visibility       []string   `json:"visibility"`
	IsTrashed        []bool     `json:"isTrashed"`
	IsImage          []bool     `json:"isImage"`
	Thumbhash        []*string  `json:"thumbhash"`
	FileCreatedAt    []string   `json:"fileCreatedAt"`
	CreatedAt        []string   `json:"createdAt"`
	LocalOffsetHours []float64  `json:"localOffsetHours"`
	Duration         []*int64   `json:"duration"`
	ProjectionType   []*string  `json:"projectionType"`
	LivePhotoVideoID []*string  `json:"livePhotoVideoId"`
	City             []*string  `json:"city"`
	Country          []*string  `json:"country"`
	Latitude         []*float64 `json:"latitude"`
	Longitude        []*float64 `json:"longitude"`
}

func parseBucket(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02", time.RFC3339Nano} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func (s *Server) timeBucket(w http.ResponseWriter, r *http.Request) {
	f, ok := timelineFilter(w, r)
	if !ok {
		return
	}
	month, ok := parseBucket(r.URL.Query().Get("timeBucket"))
	if !ok {
		writeError(w, http.StatusBadRequest, "timeBucket must be a date")
		return
	}
	assets, err := s.store.BucketAssets(r.Context(), f, month)
	if err != nil {
		internalError(w, r, err)
		return
	}

	n := len(assets)
	res := timeBucketAssetsDTO{
		ID:               make([]string, n),
		OwnerID:          make([]string, n),
		Ratio:            make([]float64, n),
		IsFavorite:       make([]bool, n),
		Visibility:       make([]string, n),
		IsTrashed:        make([]bool, n),
		IsImage:          make([]bool, n),
		Thumbhash:        make([]*string, n),
		FileCreatedAt:    make([]string, n),
		CreatedAt:        make([]string, n),
		LocalOffsetHours: make([]float64, n),
		Duration:         make([]*int64, n),
		ProjectionType:   make([]*string, n),
		LivePhotoVideoID: make([]*string, n),
		City:             make([]*string, n),
		Country:          make([]*string, n),
		Latitude:         make([]*float64, n),
		Longitude:        make([]*float64, n),
	}
	for i, a := range assets {
		res.ID[i] = a.ID
		res.OwnerID[i] = a.OwnerID
		res.Ratio[i] = 1
		if a.Width != nil && a.Height != nil && *a.Height > 0 {
			res.Ratio[i] = float64(*a.Width) / float64(*a.Height)
		}
		res.IsFavorite[i] = a.IsFavorite
		res.Visibility[i] = a.Visibility
		res.IsTrashed[i] = a.DeletedAt != nil
		res.IsImage[i] = a.Type == store.AssetTypeImage
		if len(a.Thumbhash) > 0 {
			t := base64.StdEncoding.EncodeToString(a.Thumbhash)
			res.Thumbhash[i] = &t
		}
		res.FileCreatedAt[i] = formatJSONTime(a.FileCreatedAt)
		res.CreatedAt[i] = formatJSONTime(a.CreatedAt)
		res.LocalOffsetHours[i] = a.LocalOffsetHours()
		res.Duration[i] = a.Duration
		res.LivePhotoVideoID[i] = a.LivePhotoVideoID
		res.Latitude[i] = a.Latitude
		res.Longitude[i] = a.Longitude
	}
	writeJSON(w, http.StatusOK, res)
}
