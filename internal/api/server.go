package api

import (
	"fmt"
	"net/http"
	"strings"
	"syscall"

	"g5d.dev/fotomi/internal/analysis"
	"g5d.dev/fotomi/internal/media"
)

type version struct {
	Major int `json:"major"`
	Minor int `json:"minor"`
	Patch int `json:"patch"`
}

func parseVersion(s string) (version, error) {
	var v version
	if _, err := fmt.Sscanf(s, "%d.%d.%d", &v.Major, &v.Minor, &v.Patch); err != nil {
		return v, fmt.Errorf("invalid Immich version %q: %w", s, err)
	}
	return v, nil
}

func (v version) String() string {
	return fmt.Sprintf("v%d.%d.%d", v.Major, v.Minor, v.Patch)
}

func (s *Server) wellKnown(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"api": map[string]any{"endpoint": "/api"}})
}

func (s *Server) ping(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"res": "pong"})
}

// featureLevel is Immich's ServerFeatureLevel; level 2 would advertise passkey support.
const featureLevel = 1

func (s *Server) versionDTO() map[string]any {
	return map[string]any{
		"major":        s.version.Major,
		"minor":        s.version.Minor,
		"patch":        s.version.Patch,
		"prerelease":   nil,
		"featureLevel": featureLevel,
	}
}

func (s *Server) serverVersion(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.versionDTO())
}

func (s *Server) versionHistory(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, []any{})
}

func (s *Server) serverFeatures(w http.ResponseWriter, _ *http.Request) {
	var ml analysis.Features
	if s.analysis != nil {
		ml = s.analysis.Features()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"backups":             false,
		"configFile":          false,
		"duplicateDetection":  ml.Duplicates,
		"email":               false,
		"facialRecognition":   ml.Faces,
		"importFaces":         false,
		"map":                 s.mapEnabled(),
		"oauth":               true,
		"oauthAutoLaunch":     s.config.OIDC.AutoLaunch,
		"ocr":                 ml.OCR,
		"passwordLogin":       false,
		"realtimeTranscoding": false,
		"reverseGeocoding":    s.config.Geocoder != nil && s.config.Geocoder.Ready(),
		"search":              true,
		"sidecar":             true,
		"smartSearch":         ml.SmartSearch,
		"trash":               true,
	})
}

func (s *Server) serverConfig(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"externalDomain":   strings.TrimSuffix(s.config.ShareURL, "/"),
		"isInitialized":    true,
		"isOnboarded":      true,
		"loginPageMessage": "",
		"maintenanceMode":  false,
		"mapDarkStyleUrl":  s.config.MapDarkStyle,
		"mapLightStyleUrl": s.config.MapLightStyle,
		"minFaces":         s.minFaces(),
		"oauthButtonText":  s.config.OIDC.ButtonText,
		"publicUsers":      true,
		"trashDays":        30,
		"userDeleteDelay":  7,
	})
}

func (s *Server) publicConfig(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ffmpeg": map[string]any{"realtime": map[string]bool{"enabled": false}},
		"map":    map[string]any{"enabled": s.mapEnabled(), "darkStyle": s.config.MapDarkStyle, "lightStyle": s.config.MapLightStyle},
		"oauth": map[string]any{
			"enabled":    true,
			"autoLaunch": s.config.OIDC.AutoLaunch,
			"buttonText": s.config.OIDC.ButtonText,
		},
		"passkey":       map[string]bool{"enabled": false},
		"passwordLogin": map[string]bool{"enabled": false},
		"server":        map[string]string{"loginPageMessage": ""},
	})
}

func (s *Server) mediaTypes(w http.ResponseWriter, _ *http.Request) {
	images, videos, sidecars := media.SupportedExtensions()
	writeJSON(w, http.StatusOK, map[string][]string{"image": images, "video": videos, "sidecar": sidecars})
}

func (s *Server) theme(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"customCss": ""})
}

func (s *Server) about(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"version":    s.version.String(),
		"versionUrl": "",
		"licensed":   false,
	})
}

func (s *Server) storage(w http.ResponseWriter, r *http.Request) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(s.config.DataDir, &st); err != nil {
		internalError(w, r, err)
		return
	}
	size := int64(st.Blocks) * int64(st.Bsize)
	available := int64(st.Bavail) * int64(st.Bsize)
	used := size - int64(st.Bfree)*int64(st.Bsize)
	percentage := 0.0
	if size > 0 {
		percentage = float64(int(float64(used)/float64(size)*10000)) / 100
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"diskSize":            humanBytes(size),
		"diskUse":             humanBytes(used),
		"diskAvailable":       humanBytes(available),
		"diskSizeRaw":         size,
		"diskUseRaw":          used,
		"diskAvailableRaw":    available,
		"diskUsagePercentage": percentage,
	})
}

func humanBytes(n int64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	f := float64(n)
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

// analysisStatus is fotomi-specific, not part of the Immich API.
func (s *Server) analysisStatus(w http.ResponseWriter, r *http.Request) {
	res := map[string]any{"enabled": s.analysis != nil, "loading": false, "pending": 0,
		"models": map[string]string{"clip": "", "faces": "", "ocr": ""}}
	if s.analysis != nil {
		st, err := s.analysis.Status(r.Context(), auth(r).user.ID)
		if err != nil {
			internalError(w, r, err)
			return
		}
		res["loading"] = st.Loading
		res["pending"] = st.Pending
		res["models"] = map[string]string{"clip": st.Models.CLIP, "faces": st.Models.Faces, "ocr": st.Models.OCR}
	}
	writeJSON(w, http.StatusOK, res)
}
