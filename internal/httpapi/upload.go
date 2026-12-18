package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const maxFileBytes int64 = 1024 * 1024 * 1024
const maxRequestBytes int64 = maxFileBytes + 1024*1024

var errFileTooLarge = errors.New("file exceeds 1 GiB")

type sourceError struct{ err error }

func (e *sourceError) Error() string { return e.err.Error() }
func (e *sourceError) Unwrap() error { return e.err }

// fileReader probes one extra byte without publishing a truncated successful object.
type fileReader struct {
	source    io.Reader
	remaining int64
	count     int64
}

func (f *fileReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if f.remaining == 0 {
		var extra [1]byte
		n, err := f.source.Read(extra[:])
		if n > 0 {
			return 0, errFileTooLarge
		}
		if err != nil && err != io.EOF {
			return 0, &sourceError{err}
		}
		return 0, err
	}
	if int64(len(p)) > f.remaining {
		p = p[:f.remaining]
	}
	n, err := f.source.Read(p)
	f.remaining -= int64(n)
	f.count += int64(n)
	if err != nil && err != io.EOF {
		return n, &sourceError{err}
	}
	return n, err
}

func (a *API) upload(w http.ResponseWriter, r *http.Request) {
	deadline := time.Now().Add(15 * time.Minute)
	controller := http.NewResponseController(w)
	// Real HTTP/1 connections support these; test recorders do not.
	for _, err := range []error{controller.SetReadDeadline(deadline), controller.SetWriteDeadline(deadline)} {
		if err != nil && !errors.Is(err, http.ErrNotSupported) {
			writeError(w, 500, "cannot configure upload deadline")
			return
		}
	}
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	// Limit the complete request, including multipart framing and trailing bytes.
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	multipart, err := r.MultipartReader()
	if err != nil {
		writeError(w, 415, "use multipart/form-data")
		return
	}
	part, err := multipart.NextPart()
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			writeError(w, 413, "request exceeds upload limit")
		} else {
			writeError(w, 400, "expected one file")
		}
		return
	}
	defer part.Close()
	name := strings.TrimSpace(part.FileName())
	if part.FormName() != "file" || name == "" || utf8.RuneCountInString(name) > 255 {
		writeError(w, 400, "expected file with filename of 1 to 255 characters")
		return
	}
	id, err := uuid.NewRandom()
	if err != nil {
		internalError(w, err)
		return
	}
	key := "originals/" + id.String() + "/source"
	keep := false
	defer func() {
		if keep {
			return
		}
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		if err := a.Objects.AbortIncomplete(cleanup, key); err != nil {
			slog.Error("incomplete upload cleanup failed", "key", key, "error", err)
		}
		if err := a.Objects.Delete(cleanup, key); err != nil {
			slog.Error("original cleanup failed", "key", key, "error", err)
		}
	}()
	reader := &fileReader{source: part, remaining: maxFileBytes}
	err = a.Objects.Put(ctx, key, reader, -1)
	if err != nil {
		var limit *http.MaxBytesError
		if errors.Is(err, errFileTooLarge) || errors.As(err, &limit) {
			writeError(w, 413, "file exceeds upload limit")
		} else if ctx.Err() != nil {
			writeError(w, 408, "upload cancelled or timed out")
		} else {
			var source *sourceError
			if errors.As(err, &source) {
				writeError(w, 400, "malformed file data")
			} else {
				slog.Error("upload failed", "error", err)
				writeError(w, 502, "object upload failed")
			}
		}
		return
	}
	if reader.count == 0 {
		writeError(w, 400, "file is empty")
		return
	}
	if _, err = multipart.NextPart(); err != io.EOF {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			writeError(w, 413, "request exceeds upload limit")
		} else {
			writeError(w, 400, "expected exactly one file and no extra fields")
		}
		return
	}
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			writeError(w, 413, "request exceeds upload limit")
		} else if ctx.Err() != nil {
			writeError(w, 408, "upload cancelled or timed out")
		} else {
			writeError(w, 400, "malformed request body")
		}
		return
	}
	dbCtx, done := context.WithTimeout(ctx, 5*time.Second)
	defer done()
	// Keep the original once registration is attempted. Database errors can leave
	// orphan files; we do not classify commit outcomes or delete sources here.
	keep = true
	result, err := a.Store.Register(dbCtx, id.String(), name, key)
	if err != nil {
		slog.Error("registration failed; original retained", "video_id", id.String(), "key", key, "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	w.Header().Set("Location", fmt.Sprintf("/v1/videos/%s", id))
	writeJSON(w, http.StatusCreated, result)
}
