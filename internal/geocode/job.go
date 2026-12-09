package geocode

import (
	"context"
	"log/slog"
	"sync"

	"g5d.dev/fotomi/internal/store"
)

// Job loads the geocoding data in the background and geocodes assets with coordinates.
type Job struct {
	store   *store.Store
	dir     string
	baseURL string
	wake    chan struct{}

	mu       sync.RWMutex
	geocoder *Geocoder
}

func NewJob(s *store.Store, dir, baseURL string) *Job {
	return &Job{store: s, dir: dir, baseURL: baseURL, wake: make(chan struct{}, 1)}
}

// Notify asks the job to look for assets that need geocoding.
func (j *Job) Notify() {
	select {
	case j.wake <- struct{}{}:
	default:
	}
}

func (j *Job) Ready() bool {
	j.mu.RLock()
	defer j.mu.RUnlock()
	return j.geocoder != nil
}

func (j *Job) Lookup(lat, lon float64) (Place, bool) {
	j.mu.RLock()
	g := j.geocoder
	j.mu.RUnlock()
	if g == nil {
		return Place{}, false
	}
	return g.Lookup(lat, lon)
}

func (j *Job) Run(ctx context.Context) {
	g, err := Load(ctx, j.dir, j.baseURL)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("Unable to load geocoding data, reverse geocoding is disabled", "error", err)
		}
		return
	}
	j.mu.Lock()
	j.geocoder = g
	j.mu.Unlock()
	slog.Info("Loaded reverse geocoding data")

	for {
		if err := j.process(ctx); err != nil && ctx.Err() == nil {
			slog.Error("Unable to geocode assets", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-j.wake:
		}
	}
}

func (j *Job) process(ctx context.Context) error {
	total := 0
	for {
		reqs, err := j.store.AssetsNeedingGeocoding(ctx, 500)
		if err != nil || len(reqs) == 0 {
			if total > 0 {
				slog.Info("Geocoded assets", "count", total)
			}
			return err
		}
		locations := make(map[string]store.Location, len(reqs))
		for _, r := range reqs {
			var l store.Location
			if p, ok := j.Lookup(r.Latitude, r.Longitude); ok {
				l = store.Location{City: nonEmpty(p.City), State: nonEmpty(p.State), Country: nonEmpty(p.Country)}
			}
			locations[r.ID] = l
		}
		if err := j.store.SetLocations(ctx, locations); err != nil {
			return err
		}
		total += len(reqs)
	}
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
