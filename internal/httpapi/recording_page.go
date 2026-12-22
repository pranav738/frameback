package httpapi

import "net/http"

func serveRecordingPage(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(recordingPageHTML))
}

const recordingPageHTML = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <meta name="color-scheme" content="dark">
  <title>Recording · Frameback</title>
  <link rel="stylesheet" href="/assets/app.css">
  <script src="/assets/hls.min.js" defer></script>
  <script src="/assets/app.js" defer></script>
</head>
<body>
  <main class="shell">
    <header class="topbar"><span class="brand">frameback<span>●</span></span><span class="eyebrow">RECORDING ROOM</span></header>
    <section class="recording" aria-labelledby="recording-title">
      <div class="heading">
        <p class="eyebrow">YOUR RECORDING</p>
        <h1 id="recording-title">Loading recording…</h1>
      </div>
      <div id="status-card" class="status-card" role="status" aria-live="polite">
        <span class="status-icon" aria-hidden="true"><span class="spinner"></span></span>
        <div class="status-copy"><p class="status-title" id="status-title">Opening recording</p><p class="status-detail" id="status-detail">Checking its status now.</p></div>
        <button class="retry-button hidden" id="retry-button" type="button">Try again</button>
      </div>
      <div id="player-wrap" class="player-wrap hidden">
        <video id="player" controls playsinline preload="metadata" aria-label="Recording video"></video>
        <div id="player-error" class="player-error hidden" role="alert">
          <span>Playback couldn’t start.</span>
          <button id="player-retry" class="retry-button" type="button">Retry playback</button>
        </div>
      </div>
      <footer><span class="footer-mark">F</span><span>Private playback, served by Frameback</span></footer>
    </section>
  </main>
</body>
</html>`
