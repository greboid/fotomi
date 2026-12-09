# Implemented Immich API

Targets Immich server version 3.4.2 (the default reported version, set with `-immich-version`).

- Discovery and server info: `/.well-known/immich`, `/api/server/{ping,version,version-history,features,config,media-types,theme,about,storage}`,
  `/api/public/config`
- Auth: `/api/oauth/{authorize,callback,mobile-redirect}`, `/api/auth/{logout,validateToken,status}`
  (`/api/auth/login` returns 401)
- Users: `/api/users`, `/api/users/me`, `/api/users/me/preferences`, `/api/users/{id}`
- Assets: upload, `bulk-upload-check`, `exist`, `statistics`, get/update/bulk update (favourite, visibility,
  latitude and longitude), trash/delete, `thumbnail`, `original`, `video/playback`, live photo linking
  (`livePhotoVideoId`). Camera RAW files are decoded with LibRaw.
- XMP sidecars: uploaded as `sidecarData` and stored beside the original. Their capture date, GPS position,
  make and model override the file's own. Location edits are written back to the sidecar, which is created
  if the asset has none; only the GPS properties are changed.
- Trash: `/api/trash/{empty,restore,restore/assets}`
- Timeline: `/api/timeline/buckets`, `/api/timeline/bucket` (including `personId` and `albumId`)
- Search: `/api/search/smart` (text or `queryAssetId`), `/api/search/metadata`, `/api/search/person`. Filters
  supported: people, albums, OCR text, favourite, type, visibility, filename, taken date, make, model, city,
  state and country, either as top-level fields or in `filter` (`personIds.all`, `albumIds.all`,
  `ocr.matches`, `eq` comparisons)
- People and faces: `/api/people` (list, create, bulk update, delete), `/api/people/{id}` (get, update
  including `featureFaceAssetId`, delete, `statistics`, `thumbnail`, `merge`, `reassign`), `/api/faces`
  (list for an asset, create a manual face), `/api/faces/{id}` (reassign, delete)
- Albums: `/api/albums` (list, create), `/api/albums/statistics`, `/api/albums/assets`, `/api/albums/{id}`
  (get, update, delete), `/api/albums/{id}/assets` (add, remove), `/api/albums/{id}/map-markers`. Albums
  belong to one user; the sharing endpoints return 400.
- Shared links: `/api/shared-links` (list, create), `/api/shared-links/{id}` (get, update, delete),
  `/api/shared-links/{id}/assets` (add, remove). Links share an album or individual assets, with an optional
  password, expiry and custom slug, and can disallow downloads or hide metadata. Uploading to links is not
  supported. Links are viewed on fotomi's own share page (see [Shared links](config.md#shared-links)), not
  through the Immich web client, so `/api/shared-links/me` and `/api/shared-links/login` are not implemented.
- Map: `/api/map/markers`, `/api/map/reverse-geocode`. Places come from the nearest GeoNames city within
  25 km; unlike Immich there is no fallback to country boundaries.
- Duplicates: `/api/duplicates` (list, delete), `/api/duplicates/{id}`, `/api/duplicates/resolve`
- OCR: `/api/assets/{id}/ocr`
- Mobile sync: `/api/sync/stream` and `/api/sync/ack`. The stream sends `AuthUserV2`, `UserV1`, `AssetV2`,
  `AssetDeleteV1`, `AssetExifV1`, `PersonV1`, `PersonDeleteV1`, `AssetFaceV1`/`V2`/`V3`, `AssetFaceDeleteV1`,
  `AssetOcrV1`, `AssetOcrDeleteV1`, `AlbumV1`/`V2`, `AlbumDeleteV1`, `AlbumUserV1` (the owner only),
  `AlbumToAssetV1` and `AlbumToAssetDeleteV1` entities; other requested types (shared album assets,
  partners, memories and so on) are accepted and send nothing.
- Live updates: `/api/socket.io` (Socket.IO v5 over Engine.IO v4, websocket transport only). Sends
  `on_server_version`, `on_upload_success`, `AssetUploadReadyV2`, `on_asset_update`, `on_asset_trash`,
  `on_asset_restore` and `on_asset_delete`.

Not yet implemented: sharing between users (shared albums and partners).
