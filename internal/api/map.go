package api

import (
	"math"
	"net/http"
	"strconv"
	"time"

	"g5d.dev/fotomi/internal/store"
)

func (s *Server) mapEnabled() bool {
	return s.config.MapLightStyle != "" && s.config.MapDarkStyle != ""
}

type mapMarkerDTO struct {
	ID      string  `json:"id"`
	Lat     float64 `json:"lat"`
	Lon     float64 `json:"lon"`
	City    *string `json:"city"`
	State   *string `json:"state"`
	Country *string `json:"country"`
}

func toMapMarkerDTOs(markers []store.MapMarker) []mapMarkerDTO {
	dtos := make([]mapMarkerDTO, len(markers))
	for i, m := range markers {
		dtos[i] = mapMarkerDTO{ID: m.ID, Lat: m.Latitude, Lon: m.Longitude, City: m.City, State: m.State, Country: m.Country}
	}
	return dtos
}

// Partner and shared album options are accepted and ignored.
func (s *Server) mapMarkers(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.MapFilter{OwnerID: auth(r).user.ID}
	f.WithArchived, _ = strconv.ParseBool(q.Get("isArchived"))
	if v := q.Get("isFavorite"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "isFavorite must be a boolean")
			return
		}
		f.IsFavorite = &b
	}
	for name, dst := range map[string]**time.Time{"fileCreatedAfter": &f.FileCreatedAfter, "fileCreatedBefore": &f.FileCreatedBefore} {
		if v := q.Get(name); v != "" {
			t, ok := parseTimeField(v)
			if !ok {
				writeError(w, http.StatusBadRequest, name+" must be a date")
				return
			}
			*dst = &t
		}
	}
	markers, err := s.store.MapMarkers(r.Context(), f)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toMapMarkerDTOs(markers))
}

type reverseGeocodeDTO struct {
	City    *string `json:"city"`
	State   *string `json:"state"`
	Country *string `json:"country"`
}

func (s *Server) reverseGeocode(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	lat, err1 := strconv.ParseFloat(q.Get("lat"), 64)
	lon, err2 := strconv.ParseFloat(q.Get("lon"), 64)
	if err1 != nil || err2 != nil || math.Abs(lat) > 90 || math.Abs(lon) > 180 {
		writeError(w, http.StatusBadRequest, "lat and lon must be valid coordinates")
		return
	}
	res := []reverseGeocodeDTO{}
	if s.config.Geocoder != nil {
		if p, ok := s.config.Geocoder.Lookup(lat, lon); ok {
			res = append(res, reverseGeocodeDTO{City: optional(p.City), State: optional(p.State), Country: optional(p.Country)})
		}
	}
	writeJSON(w, http.StatusOK, res)
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
