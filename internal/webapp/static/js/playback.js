// A single audio element follows the room clock. Local preferences never change room playback.
import {canControl, emit, notify, on, playbackPosition, preferences, safeURL, send, state} from './core.js';

export function createPlayback(audio) {
    let source = '';
    let mediaAvailable = false;
    let hls = null;
    let hlsScript = null;
    let generation = 0;
    let retryTimer = null;
    let bufferingTimer = null;
    let retries = 0;
    let playPending = null;
    let lastSync = 0;
    let disposed = false;
    let observedTime = 0;
    let aligned = false;
    let pendingSeek = null, pendingSeekTimer = null;
    const bufferingStatuses = new Set(['Buffering…', 'Loading the track…']);

    function clearBuffering() {
        if (bufferingTimer) {
            clearTimeout(bufferingTimer);
            bufferingTimer = null;
        }
        if (bufferingStatuses.has(state.audioStatus)) status('');
    }

    function delayBuffering(value, delay = 400) {
        if (bufferingTimer) clearTimeout(bufferingTimer);
        if (!readyToPlay()) return;
        bufferingTimer = setTimeout(() => {
            bufferingTimer = null;
            if (readyToPlay() && (audio.paused || audio.readyState < 3)) status(value);
        }, delay);
    }

    const savedVolume = Number(preferences.get('volume', 1));
    audio.volume = Number.isFinite(savedVolume) ? Math.min(1, Math.max(0, savedVolume)) : 1;
    audio.muted = preferences.get('music-muted', false);

    function status(value) {
        if (state.audioStatus !== value) {
            state.audioStatus = value;
            emit('player-status');
        }
    }

    function destroySource() {
        hls?.destroy();
        hls = null;
        clearTimeout(retryTimer);
        if (bufferingTimer) {
            clearTimeout(bufferingTimer);
            bufferingTimer = null;
        }
    }

    function loadHlsLibrary() {
        if (window.Hls) return Promise.resolve(window.Hls);
        if (!hlsScript) hlsScript = new Promise(resolve => {
            const script = document.createElement('script');
            script.src = 'https://cdn.jsdelivr.net/npm/hls.js@1/dist/hls.min.js';
            script.async = true;
            script.onload = () => resolve(window.Hls || null);
            script.onerror = () => {
                hlsScript = null;
                resolve(null);
            };
            document.head.append(script);
        });
        return hlsScript;
    }

    function readyToPlay() {
        return state.connection === 'connected' && state.permissions.userId && state.joinedListening && state.room?.playback.status === 'playing' && state.room?.track?.ready !== false && source && mediaAvailable && !disposed;
    }

    function play() {
        if (playPending) return playPending;
        if (!readyToPlay() || !audio.paused) return Promise.resolve();
        const currentGeneration = generation;
        // A join must wait for the attempt started by synchronize before revealing the room.
        const attempt = (async () => {
            try {
                await audio.play();
                if (currentGeneration === generation && !readyToPlay()) audio.pause();
            } catch (error) {
                if (currentGeneration !== generation) return;
                if (error.name === 'NotAllowedError') {
                    state.joinedListening = false;
                    state.audioBlocked = true;
                    status('');
                    emit('listening');
                } else if (error.name !== 'AbortError') status('This track couldn’t start. Tap Retry.');
            }
        })();
        playPending = attempt;
        attempt.then(() => {
            if (currentGeneration === generation && playPending === attempt) playPending = null;
        });
        return attempt;
    }

    function seekToRoom() {
        if (audio.readyState < 1 || audio.seeking || !source || pendingSeek !== null) return;
        // Let the initial seek buffer before clock updates move its target again.
        if (aligned && audio.readyState < 3) return;
        const target = playbackPosition();
        try {
            if (Math.abs(audio.currentTime - target) > 1.2) audio.currentTime = target;
            aligned = true;
        } catch { /* The stream may not be seekable until metadata arrives. */
        }
    }

    function load(url) {
        destroySource();
        generation++;
        source = url;
        aligned = false;
        mediaAvailable = false;
        playPending = null;
        retries = 0;
        audio.pause();
        audio.removeAttribute('src');
        audio.load();
        status(state.joinedListening ? 'Loading music…' : '');
        if (!url) {
            audio.removeAttribute('src');
            audio.load();
            status('');
            return;
        }
        const parsed = new URL(url, location.origin);
        const isHls = /\.m3u8$/i.test(parsed.pathname) || /(?:format|type)=hls/i.test(parsed.search);
        if (isHls && !audio.canPlayType('application/vnd.apple.mpegurl')) {
            const currentGeneration = generation;
            loadHlsLibrary().then(Hls => {
                if (disposed || currentGeneration !== generation) return;
                if (!Hls?.isSupported()) {
                    status('This device can’t play this track.');
                    return;
                }
                mediaAvailable = true;
                hls = new Hls({enableWorker: true});
                hls.attachMedia(audio);
                hls.on(Hls.Events.MEDIA_ATTACHED, () => hls?.loadSource(url));
                hls.on(Hls.Events.MANIFEST_PARSED, () => {
                    seekToRoom();
                    play();
                });
                hls.on(Hls.Events.ERROR, (_, data) => {
                    if (!data.fatal) return;
                    if (retries++ < 2) {
                        if (data.type === Hls.ErrorTypes.NETWORK_ERROR) hls?.startLoad();
                        else if (data.type === Hls.ErrorTypes.MEDIA_ERROR) hls?.recoverMediaError();
                        else status('This track is unavailable. Tap Retry.');
                    } else status('This track is unavailable. Tap Retry.');
                });
            });
        } else {
            mediaAvailable = true;
            audio.src = url;
            audio.load();
        }
    }

    function synchronize() {
        if (disposed) return;
        const track = state.room?.track;
        let url = track && track.ready !== false ? safeURL(track.audioUrl) : '';
        const parsed = url ? new URL(url) : null;
        if (parsed?.origin === location.origin && parsed.pathname === '/stream') {
            url = state.streamToken ? `${url}&session=${encodeURIComponent(state.streamToken)}` : '';
        }
        if (url !== source) load(url);
        if (track?.ready === false) {
            status('Preparing the track…');
            return;
        }
        if (!track) {
            status('');
            return;
        }
        if (!state.joinedListening) {
            audio.pause();
            status('');
            return;
        }
        seekToRoom();
        if (readyToPlay()) play(); else {
            if (bufferingTimer) {
                clearTimeout(bufferingTimer);
                bufferingTimer = null;
            }
            audio.pause();
            if (state.room.playback.status !== 'playing') status('Paused');
        }
        emit('progress', pendingSeek ?? playbackPosition());
    }

    async function join() {
        if (disposed || state.stopped || state.connection !== 'connected' || !state.permissions.userId) return;
        state.joinedListening = true;
        state.audioBlocked = false;
        if (state.room?.track) {
            synchronize();
            await play();
        }
        emit('listening');
    }

    function tick() {
        if (disposed) return;
        if (Date.now() - lastSync > 3000) {
            lastSync = Date.now();
            if (readyToPlay()) {
                seekToRoom();
                play();
            }
        }
        emit('progress', pendingSeek ?? playbackPosition());
        if (state.sleepUntil && Date.now() >= state.sleepUntil) {
            state.sleepUntil = 0;
            state.joinedListening = false;
            audio.pause();
            emit('sleep-expired');
            emit('listening');
            notify('Sleep timer finished. Music stopped on this device.');
        }
        emit('tick');
    }

    const clock = setInterval(tick, 250);
    audio.addEventListener('loadedmetadata', synchronize);
    audio.addEventListener('canplay', () => {
        clearBuffering();
        seekToRoom();
        play();
    });
    audio.addEventListener('seeked', () => {
        observedTime = audio.currentTime;
        clearBuffering();
        play();
    });
    audio.addEventListener('timeupdate', () => {
        if (!audio.paused && Math.abs(audio.currentTime - observedTime) > .05) clearBuffering();
        observedTime = audio.currentTime;
    });
    audio.addEventListener('playing', () => {
        clearBuffering();
        status('');
    });
    audio.addEventListener('waiting', () => {
        if (readyToPlay()) delayBuffering('Buffering…');
    });
    audio.addEventListener('stalled', () => {
        if (readyToPlay() && audio.readyState < 3 && !audio.seeking) delayBuffering('Loading the track…');
    });
    audio.addEventListener('ended', () => {
        // Track transitions belong to the server timer. Client-ended events must not race it.
        status('Waiting for the next track…');
    });
    audio.addEventListener('error', () => {
        if (!source || !mediaAvailable || disposed) return;
        clearBuffering();
        status('This track is unavailable. Tap Retry.');
        if (retries++ < 2) {
            const currentGeneration = generation;
            retryTimer = setTimeout(() => {
                if (currentGeneration !== generation || !source || hls) return;
                audio.load();
                play();
            }, 1800);
        }
    });
    audio.addEventListener('volumechange', () => emit('volume'));
    on('room', () => {
        pendingSeek = null;
        clearTimeout(pendingSeekTimer);
        synchronize();
    });
    on('clock', seekToRoom);
    on('listening', synchronize);
    on('request-error', data => {
        if (data.type === 'seek') {
            pendingSeek = null;
            clearTimeout(pendingSeekTimer);
            emit('progress', playbackPosition());
        }
    });
    on('transport-lost', () => {
        audio.pause();
        status('Reconnecting your player…');
    });
    document.addEventListener('visibilitychange', () => {
        if (!document.hidden) synchronize();
    });
    on('dispose', () => {
        disposed = true;
        clearInterval(clock);
        clearTimeout(pendingSeekTimer);
        destroySource();
        audio.pause();
    });
    window.addEventListener('pageshow', e => {
        if (e.persisted) synchronize();
    });
    return {
        join,
        retry() {
            if (source) {
                const url = source;
                source = '';
                load(url);
                synchronize();
            }
        },
        toggle() {
            if (!canControl() || !state.room?.track) return;
            if (!state.joinedListening) join();
            send(state.room.playback.status === 'playing' ? 'pause' : 'resume');
        },
        seek(seconds) {
            if (!canControl() || !state.room?.track || !Number.isFinite(seconds) || seconds < 0 || (state.room.track.duration > 0 && seconds > state.room.track.duration)) return;
            if (!send('seek', {positionSeconds: seconds})) return;
            pendingSeek = seconds;
            clearTimeout(pendingSeekTimer);
            pendingSeekTimer = setTimeout(() => {
                pendingSeek = null;
                emit('progress', playbackPosition());
            }, 1500);
            emit('progress', seconds);
        },
        volume(value) {
            if (!Number.isFinite(value)) return;
            value = Math.max(0, Math.min(1, value));
            audio.volume = value;
            audio.muted = value === 0;
            preferences.set('volume', audio.volume);
            preferences.set('music-muted', audio.muted);
        },
        mute() {
            audio.muted = !audio.muted;
            if (!audio.muted && audio.volume === 0) audio.volume = .7;
            preferences.set('volume', audio.volume);
            preferences.set('music-muted', audio.muted);
        },
        getVolume() {
            return {volume: audio.volume, muted: audio.muted};
        }
    };
}
