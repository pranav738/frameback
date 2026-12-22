(() => {
  const videoId = window.location.pathname.split('/').filter(Boolean).at(-1);
  const title = document.querySelector('#recording-title');
  const statusCard = document.querySelector('#status-card');
  const readyLabel = document.querySelector('#ready-label');
  const statusTitle = document.querySelector('#status-title');
  const statusDetail = document.querySelector('#status-detail');
  const retryButton = document.querySelector('#retry-button');
  const playerWrap = document.querySelector('#player-wrap');
  const player = document.querySelector('#player');
  const playerError = document.querySelector('#player-error');
  const playerRetry = document.querySelector('#player-retry');
  const playerErrorMessage = playerError.querySelector('span');
  const nativeHLS = 'application/vnd.apple.mpegurl';
  let pollTimer = null;
  let requestInFlight = false;
  let hls = null;
  let usingNative = false;
  let playbackURL = '';

  const showStatus = (heading, detail, retry = false) => {
    statusCard.classList.remove('hidden');
    statusTitle.textContent = heading;
    statusDetail.textContent = detail;
    retryButton.classList.toggle('hidden', !retry);
    const spinner = statusCard.querySelector('.spinner');
    spinner.classList.toggle('hidden', !['Opening recording', 'Queued', 'Processing'].includes(heading));
    statusCard.classList.toggle('is-error', retry);
  };

  const showUnavailable = (message) => {
    showStatus('Recording unavailable', message, true);
  };

  const stopPolling = () => {
    if (pollTimer !== null) window.clearTimeout(pollTimer);
    pollTimer = null;
  };

  const schedulePoll = () => {
    stopPolling();
    pollTimer = window.setTimeout(loadRecording, 2000);
  };

  const teardownPlayer = () => {
    if (hls) {
      hls.destroy();
      hls = null;
    }
    player.removeAttribute('src');
    player.load();
  };

  const playbackFailed = () => {
    playerError.classList.remove('hidden');
  };

  const startPlayback = (preferHls = false) => {
    playerError.classList.add('hidden');
    playerErrorMessage.textContent = 'Playback couldn’t start.';
    usingNative = false;
    teardownPlayer();

    const hlsSupported = window.Hls?.isSupported();
    if (player.canPlayType(nativeHLS) && !(preferHls && hlsSupported)) {
      usingNative = true;
      player.src = playbackURL;
      player.load();
      return;
    }
    if (hlsSupported) {
      hls = new window.Hls({ enableWorker: true });
      hls.on(window.Hls.Events.ERROR, (_event, data) => {
        if (data.fatal) playbackFailed();
      });
      hls.loadSource(playbackURL);
      hls.attachMedia(player);
      return;
    }
    playerErrorMessage.textContent = 'This browser can’t play HLS video.';
    playbackFailed();
  };

  const startReady = (url) => {
    stopPolling();
    try {
      const mediaURL = new URL(url, window.location.origin);
      if (mediaURL.origin !== window.location.origin) throw new Error('cross-origin playback URL');
      playbackURL = mediaURL.href;
    } catch (_error) {
      showUnavailable('The recording’s playback address is unavailable.');
      return;
    }
    statusCard.classList.add('hidden');
    readyLabel.classList.remove('hidden');
    playerWrap.classList.remove('hidden');
    startPlayback();
  };

  async function loadRecording() {
    if (requestInFlight) return;
    requestInFlight = true;
    try {
      const response = await fetch(`/v1/videos/${encodeURIComponent(videoId)}`, {
        headers: { Accept: 'application/json' },
        cache: 'no-store',
      });
      if (response.status === 400 || response.status === 404) {
        stopPolling();
        showStatus('Recording not found', 'This recording may have been removed or the link may be incorrect.');
        return;
      }
      if (!response.ok) {
        showUnavailable('Frameback couldn’t check this recording. Try again in a moment.');
        return;
      }
      const detail = await response.json();
      const filename = detail?.video?.original_filename;
      if (typeof filename === 'string' && filename.trim()) {
        title.textContent = filename;
        document.title = `${filename} · Frameback`;
      } else {
        title.textContent = 'Recording';
      }
      if (detail?.job?.status === 'queued') {
        showStatus('Queued', 'Your recording is waiting to be processed. This page will update automatically.');
        schedulePoll();
      } else if (detail?.job?.status === 'running') {
        showStatus('Processing', 'Your recording is being prepared for playback. This page will update automatically.');
        schedulePoll();
      } else if (detail?.job?.status === 'failed') {
        stopPolling();
        showStatus('Processing failed', 'This recording couldn’t be prepared for playback.');
      } else if (detail?.job?.status === 'succeeded' && typeof detail.playback_url === 'string' && detail.playback_url) {
        startReady(detail.playback_url);
      } else if (detail?.job?.status === 'succeeded') {
        showUnavailable('The recording is marked ready, but its playback address is missing.');
      } else {
        showUnavailable('Frameback received an unexpected recording status. Try again later.');
      }
    } catch (_error) {
      showUnavailable('Frameback couldn’t reach the recording service. Check your connection and try again.');
    } finally {
      requestInFlight = false;
    }
  }

  retryButton.addEventListener('click', () => {
    stopPolling();
    showStatus('Opening recording', 'Checking its status now.');
    loadRecording();
  });
  playerRetry.addEventListener('click', () => startPlayback(hls !== null));
  player.addEventListener('error', () => {
    if (usingNative && window.Hls?.isSupported()) {
      startPlayback(true);
      return;
    }
    playbackFailed();
  });
  loadRecording();
})();
