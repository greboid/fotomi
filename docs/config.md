# Configuration

All flags can also be set via environment variables (`data-dir` → `DATA_DIR`).

| Flag                 | Default        | Description                                                  |
|----------------------|----------------|--------------------------------------------------------------|
| `-listen`            | `:2283`        | Address to listen for HTTP requests on.                      |
| `-data-dir`          | `data`         | Directory for the database, uploads and thumbnails.          |
| `-database`          | `<data-dir>/fotomi.db` | Path to the SQLite database.                         |
| `-ffmpeg`            | `ffmpeg`       | Name or path of the ffmpeg binary.                           |
| `-video-transcode`   | `required`     | When to transcode videos: `disabled`, `required`, `optimal` or `all`. See [Video transcoding](#video-transcoding). |
| `-video-resolution`  | `720`          | Maximum shorter side of transcoded videos (0 keeps the original size). |
| `-video-crf`         | `23`           | x264 constant rate factor; lower is higher quality.          |
| `-video-preset`      | `ultrafast`    | x264 preset.                                                 |
| `-transcode-workers` | `1`            | Concurrent video transcodes.                                 |
| `-libraw`            |                | Path to the LibRaw library for camera RAW files. Searched for in the default library paths if unset. |
| `-workers`           | `2`            | Concurrent thumbnail generation workers.                     |
| `-immich-version`    | `3.4.2`        | Immich server version reported to clients.                   |
| `-max-upload-bytes`  | `0`            | Maximum size of a single upload request (0 for no limit).    |
| `-public-url`        |                | External base URL. Derived from each request if unset.       |
| `-share-url`         |                | Base URL for shared links, on a different host to the main URL. See [Shared links](#shared-links). |
| `-map-light-style`  | `https://tiles.immich.cloud/v1/style/light.json` | MapLibre style URL for the light map. Empty disables the map. |
| `-map-dark-style`   | `https://tiles.immich.cloud/v1/style/dark.json` | MapLibre style URL for the dark map. Empty disables the map. |
| `-reverse-geocoding` | `true`        | Resolve GPS coordinates to city, state and country.          |
| `-geodata-dir`       | `<data-dir>/geodata` | Directory for reverse geocoding data.                  |
| `-geodata-url`       | `https://download.geonames.org/export/dump` | Where missing GeoNames data is downloaded from. Empty disables downloads. |
| `-oidc-issuer`       |                | OIDC issuer URL. Required.                                   |
| `-oidc-client-id`    |                | OIDC client ID. Required.                                    |
| `-oidc-client-secret`|                | OIDC client secret. Leave empty for public clients.          |
| `-oidc-scopes`       | `openid email profile` | Space-separated scopes to request.                   |
| `-oidc-button-text`  | `Login with OIDC` | Login button text in the Immich apps and web interface.   |
| `-oidc-auto-launch`  | `false`        | Skip the login page and go straight to the provider.         |
| `-oidc-mobile-redirect-override` | `false` | Use `/api/oauth/mobile-redirect` as the mobile redirect URI. |
| `-onnxruntime`       |                | Path to the ONNX Runtime library. Searched for in the default library paths if unset. |
| `-model-dir`         | `<data-dir>/models` | Directory for machine learning models.                  |
| `-model-url`         | `https://huggingface.co/immich-app` | Where missing models are downloaded from. Empty disables downloads. |
| `-clip-model`        | `ViT-B-32__openai` | CLIP model for smart search and duplicate detection. Empty disables both. |
| `-face-model`        | `buffalo_l`    | Facial recognition model. Empty disables it.                 |
| `-ocr-model`         | `PP-OCRv5_mobile` | OCR model. Empty disables it.                             |
| `-ml-workers`        | `1`            | Assets analysed concurrently.                                |
| `-ml-threads`        | `0`            | Threads per model inference (0 lets ONNX Runtime decide).    |
| `-duplicate-max-distance` | `0.02`    | Largest CLIP distance at which assets are duplicates. 0 disables CLIP duplicate detection. |
| `-duplicate-max-hash-distance` | `8`  | Most bits by which 64-bit perceptual hashes may differ for assets to be duplicates. 0 disables it. |
| `-face-max-distance` | `0.5`          | Largest distance at which faces are the same person.         |
| `-min-faces`         | `3`            | Similar faces needed to create a person.                     |
| `-min-face-score`    | `0.7`          | Minimum face detection confidence.                           |
| `-log.level`         | `info`         | `debug`, `info`, `warn` or `error`.                          |
| `-log.format`        | `text`         | `text` or `json`.                                            |

## Login

Login is via OIDC only; there are no passwords. Anyone the provider
authenticates gets an account on first login, and every account is an admin,
so restrict access at the provider. Accounts are matched by the `sub` claim, and
an `email` claim is required (read from the ID token, or from userinfo if it's
missing there).

Register these redirect URIs with the provider:

- `https://<host>/auth/login` for the web interface
- `app.immich:///oauth-callback` for the mobile app, or, if the provider only
  accepts http(s) URIs, `https://<host>/api/oauth/mobile-redirect` together with
  `-oidc-mobile-redirect-override`

## Shared links

Shared links give anyone with the link read-only access to an album or to individual photos and videos. They
can be created in the web interface (the Share button on an album, or "Create a link" in a photo's details) and
in the Immich mobile app, and are listed under "Shared links".

Links are viewed at `/share/<key>`, or `/s/<slug>` if the link has a custom slug. The page loads nothing from
the main web interface or the API. It only uses the link's own endpoints, which check the link's key, expiry
and password for each request.

Set `-share-url` (for example `https://p.example.com`) to serve links from a separate host, and point that host
at fotomi. Requests to the share host only reach the share page and the link endpoints. Everything else,
including the API, login and web interface, returns 404. Links stay available on the main host too. The mobile
app builds the links it copies from this URL (reported as `externalDomain`).

Link options:

- **Password**: the viewer must enter it first. As in Immich, it is stored as-is so the owner can see it, and
  changing it signs out everyone who entered the old one.
- **Allow downloads**: when off, only the resized previews are served, never the original file.
- **Show metadata**: when off, the share page shows no file names, dates, camera or location. Downloads are a
  full-resolution JPEG (images) or an MP4 remux (videos) with all metadata removed, and videos are played from
  a remux without metadata. These copies are created on first request and cached in `<data-dir>/stripped`.
  Files that are neither images nor videos can't be downloaded.

Album links show the album as it is now, including photos added after the link was created. Trashed, hidden and
locked assets are never shown.

## Video transcoding

Videos that browsers can't play are transcoded by ffmpeg to H.264/AAC MP4 in `<data-dir>/encoded-video`,
and served for playback in place of the original. With `required`, an MP4 containing 8-bit H.264
video and AAC audio (or no audio) is served as-is, a MOV with those streams is remuxed into MP4 without
re-encoding (Firefox doesn't play QuickTime files), and everything else is transcoded; `optimal` also
transcodes videos whose shorter side exceeds `-video-resolution`; `all` transcodes every video. Changing
any of the video settings reprocesses existing videos on the next start. Failed transcodes are not
retried until the settings change. HDR videos are converted without tone mapping, so their colours
will be off.

## Machine learning

Smart search, duplicate detection, facial recognition and OCR need ONNX Runtime (included in the container).
If it can't be loaded, fotomi runs without them. Missing models are downloaded into `-model-dir` on first
start (about 800 MB with the defaults); to run offline, pre-populate that directory and set `-model-url=`.
