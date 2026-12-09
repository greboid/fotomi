package api

import (
	"errors"
	"log/slog"
	"net/http"

	"g5d.dev/fotomi/internal/socketio"
	"g5d.dev/fotomi/internal/store"
)

func (s *Server) socketIdentity(r *http.Request) (socketio.Identity, bool) {
	info, err := s.authenticate(r)
	if err != nil {
		if !errors.Is(err, errNoToken) && !errors.Is(err, store.ErrNotFound) {
			slog.Error("Unable to authenticate websocket", "error", err)
		}
		return socketio.Identity{}, false
	}
	return socketio.Identity{UserID: info.user.ID, SessionID: info.session.ID}, true
}

func (s *Server) socketConnected(c *socketio.Conn) {
	c.Emit("on_server_version", s.versionDTO())
}

func (s *Server) assetReady(a *store.Asset) {
	if a.DeletedAt != nil || (a.Visibility != store.VisibilityTimeline && a.Visibility != store.VisibilityArchive) {
		return
	}
	s.sockets.Emit(a.OwnerID, "on_upload_success", toAssetDTO(a))
	s.sockets.Emit(a.OwnerID, "AssetUploadReadyV2", map[string]any{"asset": toSyncAssetV2(a), "exif": toSyncAssetExif(a)})
}

func (s *Server) assetsUpdated(r *http.Request, ids []string) {
	owner := auth(r).user.ID
	for _, id := range ids {
		a, err := s.store.AssetByID(r.Context(), id)
		if err != nil || a.OwnerID != owner {
			continue
		}
		s.sockets.Emit(owner, "on_asset_update", toAssetDTO(a))
	}
}

func (s *Server) assetsDeleted(ownerID string, deleted []*store.Asset) {
	ids := make([]string, len(deleted))
	for i, a := range deleted {
		ids[i] = a.ID
		s.sockets.Emit(ownerID, "on_asset_delete", a.ID)
	}
	if s.analysis != nil {
		s.analysis.AssetsRemoved(ids)
	}
}
