package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/csmith/envflag/v2"
	"github.com/csmith/middleware"
	"github.com/csmith/slogflags"

	"g5d.dev/fotomi/internal/analysis"
	"g5d.dev/fotomi/internal/api"
	"g5d.dev/fotomi/internal/geocode"
	"g5d.dev/fotomi/internal/library"
	"g5d.dev/fotomi/internal/libraw"
	"g5d.dev/fotomi/internal/media"
	"g5d.dev/fotomi/internal/onnx"
	"g5d.dev/fotomi/internal/store"
	"g5d.dev/fotomi/internal/vips"
	"g5d.dev/fotomi/web"
)

var (
	listenAddress    = flag.String("listen", ":2283", "Address to listen for HTTP requests on.")
	dataDir          = flag.String("data-dir", "data", "Directory to store the database, uploads and thumbnails in.")
	databasePath     = flag.String("database", "", "Path to the SQLite database. Defaults to fotomi.db inside data-dir.")
	ffmpegPath       = flag.String("ffmpeg", "ffmpeg", "Name or path of the ffmpeg binary used for video thumbnails and transcoding.")
	librawPath       = flag.String("libraw", "", "Path to the LibRaw library used to decode camera RAW files. Searched for in the default library paths if unset.")
	workers          = flag.Int("workers", 2, "Number of concurrent thumbnail generation workers.")
	immichVersion    = flag.String("immich-version", "3.4.2", "Immich server version to report to clients.")
	maxUploadBytes   = flag.Int64("max-upload-bytes", 0, "Maximum size of a single upload request in bytes. 0 for no limit.")
	videoTranscode   = flag.String("video-transcode", "required", "When to transcode videos for playback: disabled, required (codec or container unplayable in browsers), optimal (required, or larger than video-resolution) or all.")
	videoResolution  = flag.Int("video-resolution", 720, "Maximum length of the shorter side of transcoded videos. 0 keeps the original size.")
	videoCRF         = flag.Int("video-crf", 23, "x264 constant rate factor for transcoded videos; lower is higher quality.")
	videoPreset      = flag.String("video-preset", "ultrafast", "x264 preset for transcoded videos.")
	transcodeWorkers = flag.Int("transcode-workers", 1, "Number of concurrent video transcodes.")
	publicURL        = flag.String("public-url", "", "Externally visible base URL, e.g. https://photos.example.com. Derived from requests if unset.")
	shareURL         = flag.String("share-url", "", "Base URL for shared links, e.g. https://p.example.com. Requests for its host are only served shared links. Shared links use the main URL if unset.")

	mapLightStyle    = flag.String("map-light-style", "https://tiles.immich.cloud/v1/style/light.json", "MapLibre style URL for the light map. Empty disables the map.")
	mapDarkStyle     = flag.String("map-dark-style", "https://tiles.immich.cloud/v1/style/dark.json", "MapLibre style URL for the dark map. Empty disables the map.")
	reverseGeocoding = flag.Bool("reverse-geocoding", true, "Resolve GPS coordinates to city, state and country.")
	geodataDir       = flag.String("geodata-dir", "", "Directory for reverse geocoding data. Defaults to geodata inside data-dir.")
	geodataURL       = flag.String("geodata-url", "https://download.geonames.org/export/dump", "Where missing GeoNames data is downloaded from. Empty disables downloads.")

	onnxRuntime          = flag.String("onnxruntime", "", "Path to the ONNX Runtime library. Searched for in the default library paths if unset.")
	modelDir             = flag.String("model-dir", "", "Directory for machine learning models. Defaults to models inside data-dir.")
	modelURL             = flag.String("model-url", "https://huggingface.co/immich-app", "Hugging Face organisation that missing models are downloaded from. Empty disables downloads.")
	clipModel            = flag.String("clip-model", "ViT-B-32__openai", "CLIP model for smart search and duplicate detection. Empty disables both.")
	faceModel            = flag.String("face-model", "buffalo_l", "Facial recognition model. Empty disables facial recognition.")
	ocrModel             = flag.String("ocr-model", "PP-OCRv5_mobile", "OCR model. Empty disables OCR.")
	mlWorkers            = flag.Int("ml-workers", 1, "Number of assets analysed concurrently.")
	mlThreads            = flag.Int("ml-threads", 0, "Threads each model uses per inference. 0 lets ONNX Runtime decide.")
	duplicateMaxDistance = flag.Float64("duplicate-max-distance", 0.02, "Largest CLIP distance at which two assets are duplicates. 0 disables CLIP duplicate detection.")
	duplicateMaxBits     = flag.Int("duplicate-max-hash-distance", 8, "Most bits by which two assets' 64-bit perceptual hashes may differ for them to be duplicates. 0 disables perceptual hash duplicate detection.")
	faceMaxDistance      = flag.Float64("face-max-distance", 0.5, "Largest distance at which two faces are treated as the same person.")
	minFaces             = flag.Int("min-faces", 3, "Number of similar faces needed to create a person.")
	minFaceScore         = flag.Float64("min-face-score", 0.7, "Minimum confidence for a detected face.")

	oidcIssuer         = flag.String("oidc-issuer", "", "OIDC issuer URL. Required.")
	oidcClientID       = flag.String("oidc-client-id", "", "OIDC client ID. Required.")
	oidcClientSecret   = flag.String("oidc-client-secret", "", "OIDC client secret. Leave empty for public clients.")
	oidcScopes         = flag.String("oidc-scopes", "openid email profile", "Space-separated OIDC scopes to request.")
	oidcButtonText     = flag.String("oidc-button-text", "Login with OIDC", "Text shown on the login button in the Immich apps.")
	oidcAutoLaunch     = flag.Bool("oidc-auto-launch", false, "Skip the login page and redirect straight to the OIDC provider.")
	oidcMobileOverride = flag.Bool("oidc-mobile-redirect-override", false, "Send the provider <public-url>/api/oauth/mobile-redirect instead of app.immich:///oauth-callback for the mobile app.")
)

func main() {
	envflag.Parse()
	slogflags.Logger(slogflags.WithSetDefault(true))

	if err := run(); err != nil {
		slog.Error("fotomi exited with an error", "error", err)
		os.Exit(1)
	}
}

func run() error {
	shareHost, err := parseShareHost(*shareURL, *publicURL)
	if err != nil {
		return err
	}

	if err := vips.Init(); err != nil {
		return fmt.Errorf("initialising libvips: %w", err)
	}
	slog.Info("Loaded libvips", "version", vips.Version())

	if err := libraw.Init(*librawPath); err != nil {
		slog.Warn("LibRaw not found, RAW files will be decoded by libvips if it can", "error", err)
	} else {
		slog.Info("Loaded LibRaw", "version", libraw.Version())
	}

	policy, err := media.ParseTranscodePolicy(*videoTranscode)
	if err != nil {
		return err
	}
	ffmpeg := media.FindFFmpeg(*ffmpegPath)
	if ffmpeg == "" {
		slog.Warn("ffmpeg not found, video thumbnails and transcodes will not be generated", "ffmpeg", *ffmpegPath)
	}

	if err := os.MkdirAll(*dataDir, 0o750); err != nil {
		return err
	}
	dbPath := *databasePath
	if dbPath == "" {
		dbPath = filepath.Join(*dataDir, "fotomi.db")
	}
	db, err := store.Open(dbPath)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer db.Close()

	lib, err := library.New(db, *dataDir, ffmpeg)
	if err != nil {
		return fmt.Errorf("initialising library: %w", err)
	}

	var transcoder *library.Transcoder
	if policy != media.TranscodeDisabled && ffmpeg != "" {
		transcoder = lib.NewTranscoder(media.TranscodeConfig{
			Policy:     policy,
			Resolution: *videoResolution,
			CRF:        *videoCRF,
			Preset:     *videoPreset,
		})
		lib.OnReady(func(a *store.Asset) {
			if a.Type == store.AssetTypeVideo {
				transcoder.Enqueue(a.ID)
			}
		})
	}

	analyser := newAnalyser(db, lib)
	if analyser != nil {
		lib.OnReady(func(a *store.Asset) { analyser.Enqueue(a.ID) })
	}

	var geocoder *geocode.Job
	if *reverseGeocoding {
		dir := *geodataDir
		if dir == "" {
			dir = filepath.Join(*dataDir, "geodata")
		}
		geocoder = geocode.NewJob(db, dir, *geodataURL)
		lib.OnReady(func(*store.Asset) { geocoder.Notify() })
	}

	config := api.Config{
		ImmichVersion:  *immichVersion,
		DataDir:        *dataDir,
		MaxUploadBytes: *maxUploadBytes,
		PublicURL:      *publicURL,
		ShareURL:       *shareURL,
		MapLightStyle:  *mapLightStyle,
		MapDarkStyle:   *mapDarkStyle,
		OIDC: api.OIDCConfig{
			Issuer:                 *oidcIssuer,
			ClientID:               *oidcClientID,
			ClientSecret:           *oidcClientSecret,
			Scopes:                 strings.Fields(*oidcScopes),
			ButtonText:             *oidcButtonText,
			AutoLaunch:             *oidcAutoLaunch,
			MobileRedirectOverride: *oidcMobileOverride,
		},
	}
	if geocoder != nil {
		config.Geocoder = geocoder
	}
	apiServer, err := api.New(db, lib, analyser, config)
	if err != nil {
		return err
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	workersDone := make(chan struct{})
	go func() {
		lib.Run(ctx, *workers)
		close(workersDone)
	}()
	analysisDone := make(chan struct{})
	go func() {
		if analyser != nil {
			analyser.Run(ctx)
		}
		close(analysisDone)
	}()

	transcodeDone := make(chan struct{})
	go func() {
		if transcoder != nil {
			transcoder.Run(ctx, *transcodeWorkers)
		}
		close(transcodeDone)
	}()

	geocodeDone := make(chan struct{})
	go func() {
		if geocoder != nil {
			geocoder.Run(ctx)
		}
		close(geocodeDone)
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	apiServer.Register(mux)
	web.Register(mux)
	apiServer.RegisterShare(mux)
	web.RegisterShare(mux)

	shareMux := http.NewServeMux()
	apiServer.RegisterShare(shareMux)
	web.RegisterShare(shareMux)
	root := routeShareHost(shareHost, mux, shareMux)

	handler := middleware.Chain(middleware.WithMiddleware(
		middleware.Compress(middleware.WithCompressionCheck(compressible)),
		middleware.CrossOriginProtection(),
		middleware.ObserveRequests(middleware.WithRequestObserver(func(r *http.Request, res middleware.RequestResult) {
			slog.Debug("Request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", res.StatusCode,
				"bytes", res.BytesWritten,
				"duration", res.Duration,
			)
		})),
		middleware.RealAddress(),
		middleware.Recover(middleware.WithPanicLogger(func(r *http.Request, err any) {
			slog.Error("Panic serving request", "method", r.Method, "path", r.URL.Path, "error", err)
		})),
	))(root)

	srv := &http.Server{
		Addr:              *listenAddress,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	errs := make(chan error, 1)
	go func() {
		slog.Info("Starting HTTP server", "address", *listenAddress)
		errs <- srv.ListenAndServe()
	}()

	select {
	case err := <-errs:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		slog.Info("Shutting down")
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer shutdownCancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			slog.Warn("Error during HTTP shutdown", "error", err)
		}
	}
	<-workersDone
	<-analysisDone
	<-geocodeDone
	<-transcodeDone
	return nil
}

// newAnalyser returns nil if every model is disabled or ONNX Runtime cannot be loaded.
func newAnalyser(db *store.Store, lib *library.Library) *analysis.Analyser {
	if *clipModel == "" && *faceModel == "" && *ocrModel == "" {
		return nil
	}
	if err := onnx.Init(*onnxRuntime); err != nil {
		slog.Warn("ONNX Runtime not found, machine learning is disabled", "error", err)
		return nil
	}
	slog.Info("Loaded ONNX Runtime", "version", onnx.Version())
	dir := *modelDir
	if dir == "" {
		dir = filepath.Join(*dataDir, "models")
	}
	return analysis.New(db, lib, analysis.Config{
		ModelDir:                 dir,
		ModelURL:                 *modelURL,
		CLIPModel:                *clipModel,
		FaceModel:                *faceModel,
		OCRModel:                 *ocrModel,
		Workers:                  *mlWorkers,
		Threads:                  *mlThreads,
		DuplicateMaxDistance:     float32(*duplicateMaxDistance),
		DuplicateMaxHashDistance: *duplicateMaxBits,
		FaceMaxDistance:          float32(*faceMaxDistance),
		MinFaces:                 *minFaces,
		MinFaceScore:             *minFaceScore,
	})
}

// parseShareHost returns the host of the share URL, which must differ from the public URL's.
func parseShareHost(shareURL, publicURL string) (string, error) {
	if shareURL == "" {
		return "", nil
	}
	u, err := url.Parse(shareURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("invalid share URL %q: must be an http(s) URL with no path", shareURL)
	}
	if p, err := url.Parse(publicURL); err == nil && strings.EqualFold(p.Host, u.Host) {
		return "", errors.New("the share URL must have a different host to the public URL")
	}
	return u.Host, nil
}

// routeShareHost sends requests for the share host to share, and everything else to main.
func routeShareHost(shareHost string, main, share http.Handler) http.Handler {
	if shareHost == "" {
		return main
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Host, shareHost) {
			share.ServeHTTP(w, r)
			return
		}
		main.ServeHTTP(w, r)
	})
}
