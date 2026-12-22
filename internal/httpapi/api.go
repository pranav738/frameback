package httpapi

import (
	"context"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"mediaproc/internal/store"
)

//go:embed web/*
var recordingWeb embed.FS

type ObjectStorage interface {
	Put(context.Context, string, io.Reader, int64) error
	Delete(context.Context, string) error
	AbortIncomplete(context.Context, string) error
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
	web, err := fs.Sub(recordingWeb, "web")
	if err != nil {
		panic(err)
	}
	mux.Handle("GET /assets/{asset}", http.StripPrefix("/assets/", http.FileServer(http.FS(web))))
	mux.HandleFunc("GET /recordings/{id}", serveRecordingPage)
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
	return mux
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
	detail := struct {
		store.Registration
		PlaybackURL string `json:"playback_url,omitempty"`
	}{Registration: result}
	if result.Job.Status == "succeeded" {
		detail.PlaybackURL = "/v1/videos/" + result.Video.ID + "/media/index.m3u8"
	}
	writeJSON(w, http.StatusOK, detail)
}

func validVideoID(id string) bool {
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
		return false
	}
	b, err := hex.DecodeString(strings.ReplaceAll(id, "-", ""))
	return err == nil && len(b) == 16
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
