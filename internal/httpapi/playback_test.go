package httpapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mediaproc/internal/storage"
	"mediaproc/internal/store"
)

const playbackVideoID = "7a9d5a10-d953-4d51-a057-125662e20874"

type playbackStore struct {
	registration store.Registration
	err          error
	calls        int
}

func (s *playbackStore) Register(context.Context, string, string, string) (store.Registration, error) {
	panic("not used")
}
func (s *playbackStore) GetVideo(context.Context, string) (store.Registration, error) {
	s.calls++
	return s.registration, s.err
}
func (*playbackStore) Ping(context.Context) error { return nil }

type playbackMedia struct {
	data        string
	size        int64
	err         error
	gets, stats int
	key         string
}

func (m *playbackMedia) GetObject(_ context.Context, key string) (io.ReadCloser, int64, error) {
	m.gets++
	m.key = key
	if m.err != nil {
		return nil, -1, m.err
	}
	return io.NopCloser(strings.NewReader(m.data)), m.size, nil
}
func (m *playbackMedia) StatObject(_ context.Context, key string) (int64, error) {
	m.stats++
	m.key = key
	if m.err != nil {
		return -1, m.err
	}
	return m.size, nil
}

func registration(status string) store.Registration {
	return store.Registration{Video: store.Video{ID: playbackVideoID}, Job: store.Job{ID: "1f32cb7d-cbe6-4c62-8c65-8ae9e12cc350", Status: status}}
}

func TestPlaybackURLOnlyForSucceededVideo(t *testing.T) {
	for _, status := range []string{"queued", "running", "failed", "succeeded"} {
		t.Run(status, func(t *testing.T) {
			db := &playbackStore{registration: registration(status)}
			w := httptest.NewRecorder()
			(&API{Store: db}).Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/videos/"+strings.ToUpper(playbackVideoID), nil))
			if w.Code != http.StatusOK {
				t.Fatalf("status %d", w.Code)
			}
			want := ""
			if status == "succeeded" {
				want = `"playback_url":"/v1/videos/` + playbackVideoID + `/media/index.m3u8"`
			}
			if strings.Contains(w.Body.String(), `"playback_url"`) != (want != "") || (want != "" && !strings.Contains(w.Body.String(), want)) {
				t.Fatalf("unexpected detail: %s", w.Body.String())
			}
		})
	}
}

func TestPlaybackMediaRoutes(t *testing.T) {
	for _, tc := range []struct {
		method, file, contentType string
	}{
		{http.MethodGet, "index.m3u8", "application/vnd.apple.mpegurl"},
		{http.MethodHead, "index.m3u8", "application/vnd.apple.mpegurl"},
		{http.MethodGet, "segment_007.ts", "video/mp2t"},
		{http.MethodHead, "segment_12345.ts", "video/mp2t"},
	} {
		t.Run(tc.method+"/"+tc.file, func(t *testing.T) {
			db := &playbackStore{registration: registration("succeeded")}
			media := &playbackMedia{data: "published bytes", size: 15}
			w := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, "/v1/videos/"+strings.ToUpper(playbackVideoID)+"/media/"+tc.file, nil)
			(&API{Store: db, Media: media}).Handler().ServeHTTP(w, req)
			if w.Code != http.StatusOK || w.Header().Get("Content-Type") != tc.contentType || w.Header().Get("Content-Length") != "15" {
				t.Fatalf("status=%d headers=%v", w.Code, w.Header())
			}
			wantKey := "processed/" + db.registration.Job.ID + "/360p/" + tc.file
			if media.key != wantKey || db.calls != 1 {
				t.Fatalf("key=%q calls=%d", media.key, db.calls)
			}
			if tc.method == http.MethodHead {
				if w.Body.Len() != 0 || media.stats != 1 || media.gets != 0 {
					t.Fatalf("HEAD body=%q stats=%d gets=%d", w.Body.String(), media.stats, media.gets)
				}
			} else if w.Body.String() != "published bytes" || media.gets != 1 {
				t.Fatalf("GET body=%q gets=%d", w.Body.String(), media.gets)
			}
		})
	}
}

func TestPlaybackMediaErrorsAndSafety(t *testing.T) {
	for _, tc := range []struct {
		name, id, file, jobStatus string
		dbErr, mediaErr           error
		wantStatus, wantDBCalls   int
	}{
		{"invalid UUID", "not-an-id", "index.m3u8", "succeeded", nil, nil, 400, 0},
		{"unknown file", playbackVideoID, "..%2Findex.m3u8", "succeeded", nil, nil, 404, 0},
		{"too few segment digits", playbackVideoID, "segment_12.ts", "succeeded", nil, nil, 404, 0},
		{"non ASCII digit", playbackVideoID, "segment_٠٠٧.ts", "succeeded", nil, nil, 404, 0},
		{"not ready", playbackVideoID, "index.m3u8", "running", nil, nil, 409, 1},
		{"missing video", playbackVideoID, "index.m3u8", "succeeded", pgx.ErrNoRows, nil, 404, 1},
		{"database failure", playbackVideoID, "index.m3u8", "succeeded", errors.New("database broke"), nil, 500, 1},
		{"missing media", playbackVideoID, "index.m3u8", "succeeded", nil, storage.ErrObjectNotFound, 404, 1},
		{"storage failure", playbackVideoID, "index.m3u8", "succeeded", nil, errors.New("storage broke"), 502, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &playbackStore{registration: registration(tc.jobStatus), err: tc.dbErr}
			media := &playbackMedia{data: "must not leak", size: 14, err: tc.mediaErr}
			w := httptest.NewRecorder()
			path := "/v1/videos/" + tc.id + "/media/" + tc.file
			(&API{Store: db, Media: media}).Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			if w.Code != tc.wantStatus || db.calls != tc.wantDBCalls {
				t.Fatalf("status=%d db calls=%d body=%s", w.Code, db.calls, w.Body.String())
			}
			if tc.mediaErr == nil && (media.gets != 0 || media.stats != 0) {
				t.Fatalf("storage accessed before successful response: gets=%d stats=%d", media.gets, media.stats)
			}
		})
	}
}

func TestPlaybackStreamsCompleteObject(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 2*1024*1024)
	media := &playbackMedia{data: string(data), size: int64(len(data))}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/videos/"+playbackVideoID+"/media/segment_007.ts", nil)
	(&API{Store: &playbackStore{registration: registration("succeeded")}, Media: media}).Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Body.Len() != len(data) || !bytes.Equal(w.Body.Bytes(), data) {
		t.Fatalf("stream response status=%d bytes=%d", w.Code, w.Body.Len())
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (w *deadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}

func TestPlaybackOverridesDefaultWriteDeadline(t *testing.T) {
	db := &playbackStore{registration: registration("succeeded")}
	media := &playbackMedia{data: "segment", size: 7}
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequest(http.MethodGet, "/v1/videos/"+playbackVideoID+"/media/segment_007.ts", nil)
	(&API{Store: db, Media: media}).Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || time.Until(w.deadline) <= 10*time.Second {
		t.Fatalf("status=%d deadline=%v", w.Code, w.deadline)
	}
}
