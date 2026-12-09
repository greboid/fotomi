# Development

## Building

The binary is built with `CGO_ENABLED=0`. libvips and ONNX Runtime are loaded at
runtime via [purego](https://github.com/ebitengine/purego), as is LibRaw for camera RAW files, and ffmpeg is
executed for video thumbnails and transcoding. The container is based on Alpine and links against the musl
loader directly, so `gcompat` is not required.

## Testing the models

The model tests in `internal/ml` and `internal/analysis` use images in `testdata/ml` (gitignored). They
are skipped unless `FOTOMI_ML_MODELS` names a directory containing `clip/`, `faces/` and `ocr/` model
directories. `FOTOMI_ONNXRUNTIME` can name the ONNX Runtime library if it isn't on the default path.

```sh
FOTOMI_ML_MODELS=$PWD/models go test ./internal/ml ./internal/analysis
```

The test set layout:

- `general/`: unlabelled CC0 photos (people, animals, vehicles, food, signs, etc.).
- `faces/<person>/`: several photos of the same person, including group shots and hard cases.
- `objects/<thing>/`: several photos of the same kind of object or landmark.
- `near-duplicates/<id>/`: an `-original` plus `half` (50% resize), `q35` (JPEG quality 35), `crop` (90%
  centre crop) and `bright` (+10–15% brightness/saturation) variants.
- `attribution.jsonl`: one line per file with `path`, `category`, `title`, `creator`, `license`,
  `foreign_landing_url` and, for near-duplicates, `derived_from` and `variant`.

The images show real people; keep them to local development.

## Testing RAW decoding

`TestGenerateRAW` in `internal/media` is skipped unless `FOTOMI_RAW_SAMPLE` names a complete camera RAW file
(for example one from [raw.pixls.us](https://raw.pixls.us/)) and LibRaw is installed.

## Testing against the Immich API spec

`TestImmichConformance` validates responses, including every sync stream line, against an Immich OpenAPI
spec. It is skipped unless `FOTOMI_IMMICH_SPEC` names the spec file:

```sh
curl -fsSL -o immich-openapi.json \
  https://raw.githubusercontent.com/immich-app/immich/v3.4.2/open-api/immich-openapi-specs.json
FOTOMI_IMMICH_SPEC=$PWD/immich-openapi.json go test ./internal/api -run Conformance
```
