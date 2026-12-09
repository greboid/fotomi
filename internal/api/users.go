package api

import (
	"net/http"

	"g5d.dev/fotomi/internal/store"
)

type userDTO struct {
	ID               string `json:"id"`
	Email            string `json:"email"`
	Name             string `json:"name"`
	ProfileImagePath string `json:"profileImagePath"`
	AvatarColor      string `json:"avatarColor"`
	ProfileChangedAt string `json:"profileChangedAt"`
}

type userAdminDTO struct {
	userDTO
	StorageLabel         *string `json:"storageLabel"`
	ShouldChangePassword bool    `json:"shouldChangePassword"`
	IsAdmin              bool    `json:"isAdmin"`
	CreatedAt            string  `json:"createdAt"`
	DeletedAt            *string `json:"deletedAt"`
	UpdatedAt            string  `json:"updatedAt"`
	OAuthID              string  `json:"oauthId"`
	ClusterGroupID       string  `json:"clusterGroupId"`
	QuotaSizeInBytes     *int64  `json:"quotaSizeInBytes"`
	QuotaUsageInBytes    int64   `json:"quotaUsageInBytes"`
	Status               string  `json:"status"`
	License              any     `json:"license"`
}

func toUserDTO(u *store.User) userDTO {
	return userDTO{
		ID:               u.ID,
		Email:            u.Email,
		Name:             u.Name,
		AvatarColor:      "primary",
		ProfileChangedAt: formatJSONTime(u.CreatedAt),
	}
}

func toUserAdminDTO(u *store.User) userAdminDTO {
	return userAdminDTO{
		userDTO:   toUserDTO(u),
		IsAdmin:   u.IsAdmin,
		CreatedAt: formatJSONTime(u.CreatedAt),
		UpdatedAt: formatJSONTime(u.UpdatedAt),
		OAuthID:   u.OAuthID,
		// Every user is in a group of their own until sharing is implemented.
		ClusterGroupID: u.ID,
		Status:         "active",
	}
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, toUserAdminDTO(auth(r).user))
}

func (s *Server) getUser(w http.ResponseWriter, r *http.Request) {
	u, err := s.store.UserByID(r.Context(), r.PathValue("id"))
	if err != nil {
		notFoundOr(w, r, err, "User not found")
		return
	}
	writeJSON(w, http.StatusOK, toUserDTO(u))
}

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.store.ListUsers(r.Context())
	if err != nil {
		internalError(w, r, err)
		return
	}
	res := make([]userDTO, 0, len(users))
	for _, u := range users {
		res = append(res, toUserDTO(u))
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) myPreferences(w http.ResponseWriter, _ *http.Request) {
	disabled := map[string]bool{"enabled": false, "sidebarWeb": false}
	writeJSON(w, http.StatusOK, map[string]any{
		"albums":             map[string]any{"defaultAssetOrder": "desc"},
		"cast":               map[string]any{"gCastEnabled": false},
		"download":           map[string]any{"archiveSize": 4 << 30, "includeEmbeddedVideos": false},
		"emailNotifications": map[string]any{"enabled": false, "albumInvite": false, "albumUpdate": false},
		"folders":            disabled,
		"memories":           map[string]any{"enabled": false, "duration": 5, "sidebarWeb": false},
		"people":             map[string]any{"enabled": false, "sidebarWeb": false, "updateStrategy": "self"},
		"recentlyAdded":      map[string]bool{"sidebarWeb": false},
		"purchase":           map[string]any{"showSupportBadge": false, "hideBuyButtonUntil": "2100-01-01T00:00:00.000Z"},
		"ratings":            map[string]any{"enabled": false},
		"sharedLinks":        disabled,
		"tags":               disabled,
	})
}
