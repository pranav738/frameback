package httpapi

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"mediaproc/internal/store"
)

type API struct{ Store *store.Store }

func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", a.ready)
	mux.HandleFunc("POST /v1/videos", a.register)
	mux.HandleFunc("GET /v1/videos/{id}", a.getVideo)
	return mux
}

func (a *API) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := a.Store.Pool.Ping(ctx); err != nil {
		writeError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (a *API) register(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "use application/json")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	var input struct {
		OriginalFilename string `json:"original_filename"`
		SourceKey        string `json:"source_key"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body (maximum 8 KiB)")
		return
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		writeError(w, http.StatusBadRequest, "expected one JSON object")
		return
	}
	input.OriginalFilename = strings.TrimSpace(input.OriginalFilename)
	input.SourceKey = strings.TrimSpace(input.SourceKey)
	if n := utf8.RuneCountInString(input.OriginalFilename); n == 0 || n > 255 {
		writeError(w, http.StatusBadRequest, "original_filename must contain 1 to 255 characters")
		return
	}
	if n := utf8.RuneCountInString(input.SourceKey); n == 0 || n > 1024 {
		writeError(w, http.StatusBadRequest, "source_key must contain 1 to 1024 characters")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	result, err := a.Store.Register(ctx, input.OriginalFilename, input.SourceKey)
	if err != nil {
		internalError(w, err)
		return
	}
	w.Header().Set("Location", "/v1/videos/"+result.Video.ID)
	writeJSON(w, http.StatusCreated, result)
}

func (a *API) getVideo(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	validID := func(id string) bool {
		if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
			return false
		}
		b, err := hex.DecodeString(strings.ReplaceAll(id, "-", ""))
		return err == nil && len(b) == 16
	}
	if !validID(id) {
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
	writeJSON(w, http.StatusOK, result)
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
