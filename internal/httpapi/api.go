package httpapi

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"mediaproc/internal/storage"
	"mediaproc/internal/store"
)

type ObjectStorage interface {
	Put(context.Context, string, io.Reader, int64) error
	Delete(context.Context, string) error
	AbortIncomplete(context.Context, string) error
}
type MediaStorage interface {
	GetObject(context.Context, string) (io.ReadCloser, int64, error)
	StatObject(context.Context, string) (int64, error)
}
type VideoStore interface {
	Register(context.Context, string, string, string) (store.Registration, error)
	GetVideo(context.Context, string) (store.Registration, error)
	Ping(context.Context) error
}
type API struct {
	Store   VideoStore
	Objects ObjectStorage
	Media   MediaStorage
}

func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", a.ready)
	slots := make(chan struct{}, 4)
	mux.HandleFunc("POST /v1/uploads", func(w http.ResponseWriter, r *http.Request) {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			w.Header().Set("Retry-After", "1")
			writeError(w, 503, "upload capacity exhausted")
			return
		}
		a.upload(w, r)
	})
	mux.HandleFunc("GET /v1/videos/{id}", a.getVideo)
	mux.HandleFunc("GET /v1/videos/{id}/media/{file}", a.videoMedia)
	mux.HandleFunc("HEAD /v1/videos/{id}/media/{file}", a.videoMedia)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/videos/") && strings.Contains(r.URL.Path, "/media/") {
			rest := strings.TrimPrefix(r.URL.Path, "/v1/videos/")
			marker := strings.Index(rest, "/media/")
			if marker >= 0 && !validVideoID(rest[:marker]) {
				writeError(w, http.StatusBadRequest, "invalid video UUID")
				return
			}
			file := r.URL.Path[strings.LastIndex(r.URL.Path, "/media/")+len("/media/"):]
			if strings.Contains(file, "/") || (file != "index.m3u8" && !validSegmentFilename(file)) {
				writeError(w, http.StatusNotFound, "media file not found")
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func (a *API) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := a.Store.Ping(ctx); err != nil {
		writeError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (a *API) getVideo(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validVideoID(id) {
		writeError(w, http.StatusBadRequest, "invalid video UUID")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	result, err := a.Store.GetVideo(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "video not found")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	if result.Job.Status == "succeeded" {
		result.PlaybackURL = "/v1/videos/" + id + "/media/index.m3u8"
	}
	writeJSON(w, http.StatusOK, result)
}

func (a *API) videoMedia(w http.ResponseWriter, r *http.Request) {
	id, file := r.PathValue("id"), r.PathValue("file")
	if !validVideoID(id) {
		writeError(w, http.StatusBadRequest, "invalid video UUID")
		return
	}

	contentType := ""
	switch {
	case file == "index.m3u8":
		contentType = "application/vnd.apple.mpegurl"
	case validSegmentFilename(file):
		contentType = "video/mp2t"
	default:
		http.NotFound(w, r)
		return
	}
	if a.Media == nil {
		writeError(w, http.StatusBadGateway, "media storage unavailable")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	result, err := a.Store.GetVideo(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "video not found")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	if result.Job.Status != "succeeded" {
		writeError(w, http.StatusConflict, "video is not ready")
		return
	}
	key := "processed/" + result.Job.ID + "/360p/" + file

	if r.Method == http.MethodHead {
		size, err := a.Media.StatObject(r.Context(), key)
		if err != nil {
			mediaStorageError(w, err)
			return
		}
		setMediaHeaders(w, contentType, size)
		w.WriteHeader(http.StatusOK)
		return
	}

	body, size, err := a.Media.GetObject(r.Context(), key)
	if err != nil {
		mediaStorageError(w, err)
		return
	}
	defer body.Close()
	setMediaHeaders(w, contentType, size)
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, body); err != nil {
		slog.Error("media stream failed", "video_id", id, "file", file, "error", err)
	}
}

func mediaStorageError(w http.ResponseWriter, err error) {
	if errors.Is(err, storage.ErrObjectNotFound) {
		writeError(w, http.StatusNotFound, "media file not found")
		return
	}
	slog.Error("media storage operation failed", "error", err)
	writeError(w, http.StatusBadGateway, "media storage unavailable")
}

func setMediaHeaders(w http.ResponseWriter, contentType string, size int64) {
	w.Header().Set("Content-Type", contentType)
	if size >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
}

func validSegmentFilename(file string) bool {
	if len(file) < len("segment_000.ts") || !strings.HasPrefix(file, "segment_") || !strings.HasSuffix(file, ".ts") {
		return false
	}
	digits := file[len("segment_") : len(file)-len(".ts")]
	if len(digits) < 3 {
		return false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func validVideoID(id string) bool {
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
		return false
	}
	b, err := hex.DecodeString(strings.ReplaceAll(id, "-", ""))
	return err == nil && len(b) == 16 && strings.ToLower(id) == id
}

func internalError(w http.ResponseWriter, err error) {
	slog.Error("database operation failed", "error", err)
	writeError(w, http.StatusInternalServerError, "internal server error")
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
