package analysis

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

var modelFiles = map[string]struct {
	revision string
	files    []string
}{
	"clip": {"main", []string{
		"config.json", "visual/model.onnx", "visual/preprocess_cfg.json", "textual/model.onnx", "textual/tokenizer.json",
	}},
	"faces": {"main", []string{"detection/model.onnx", "recognition/model.onnx"}},
	// The OCR models' weights are stored beside the graphs as external data.
	"ocr": {"v2", []string{
		"detection/model.onnx", "detection/model.safetensors",
		"recognition/model.onnx", "recognition/model.safetensors", "recognition/charset.txt",
	}},
}

// ensureModel downloads missing files into dir/name. An empty baseURL makes missing files an error.
func ensureModel(ctx context.Context, dir, baseURL, kind, name string) (string, error) {
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return "", fmt.Errorf("invalid model name %q", name)
	}
	spec := modelFiles[kind]
	modelDir := filepath.Join(dir, name)
	for _, f := range spec.files {
		path := filepath.Join(modelDir, filepath.FromSlash(f))
		if _, err := os.Stat(path); err == nil {
			continue
		}
		if baseURL == "" {
			return "", fmt.Errorf("model file %s is missing and downloads are disabled", path)
		}
		u, err := url.JoinPath(baseURL, name, "resolve", spec.revision, f)
		if err != nil {
			return "", err
		}
		slog.Info("Downloading model file", "model", name, "file", f)
		if err := download(ctx, u, path); err != nil {
			return "", fmt.Errorf("downloading %s: %w", u, err)
		}
	}
	return modelDir, nil
}

func download(ctx context.Context, u, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %s", res.Status)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".download-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = io.Copy(tmp, res.Body)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
