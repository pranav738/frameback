package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"mediaproc/internal/storage"
)

const mediaTimeout = time.Minute

type MediaStorage interface {
	GetObject(context.Context, string) (io.ReadCloser, int64, error)
	StatObject(context.Context, string) (int64, error)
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
		writeError(w, http.StatusNotFound, "media file not found")
		return
	}

	lookupCtx, cancelLookup := context.WithTimeout(r.Context(), 5*time.Second)
	result, err := a.Store.GetVideo(lookupCtx, id)
	cancelLookup()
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
	if a.Media == nil {
		writeError(w, http.StatusBadGateway, "media storage unavailable")
		return
	}

	// Allow a slow segment transfer to outlast the server's default write timeout.
	deadline := time.Now().Add(mediaTimeout)
	if err := http.NewResponseController(w).SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		slog.Error("configure media write deadline", "video_id", id, "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	key := "processed/" + result.Job.ID + "/360p/" + file

	if r.Method == http.MethodHead {
		size, err := a.Media.StatObject(ctx, key)
		if err != nil {
			mediaStorageError(w, id, file, err)
			return
		}
		setMediaHeaders(w, contentType, size)
		w.WriteHeader(http.StatusOK)
		return
	}

	body, size, err := a.Media.GetObject(ctx, key)
	if err != nil {
		mediaStorageError(w, id, file, err)
		return
	}
	defer body.Close()
	setMediaHeaders(w, contentType, size)
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, body); err != nil {
		slog.Error("media stream failed", "video_id", id, "file", file, "error", err)
	}
}

func mediaStorageError(w http.ResponseWriter, videoID, file string, err error) {
	if errors.Is(err, storage.ErrObjectNotFound) {
		slog.Error("published media object missing", "video_id", videoID, "file", file, "error", err)
		writeError(w, http.StatusNotFound, "media file not found")
		return
	}
	slog.Error("media storage operation failed", "video_id", videoID, "file", file, "error", err)
	writeError(w, http.StatusBadGateway, "media storage unavailable")
}

func setMediaHeaders(w http.ResponseWriter, contentType string, size int64) {
	w.Header().Set("Content-Type", contentType)
	if size >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
}

func validSegmentFilename(file string) bool {
	if !strings.HasPrefix(file, "segment_") || !strings.HasSuffix(file, ".ts") {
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
