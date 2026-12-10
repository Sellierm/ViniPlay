/**
 * streamPlayer.ts
 *
 * Chooses how a server stream (/stream?...) is played:
 * - mpegts.js over Media Source Extensions on desktop browsers, Android and iPadOS;
 * - native HLS (/hls/stream.m3u8?...) on iPhone/iPod Safari and iOS home-screen apps, where
 *   MPEG-TS over MSE is not available. The server repackages the same profile output as HLS.
 *
 * Both are exposed through the subset of the mpegts.js player API the app uses, so callers keep a
 * single code path (appState.player.on / attachMediaElement / load / play / destroy ...).
 */

export interface StreamPlayer {
    on(event: string, listener: (...args: any[]) => void): void;
    attachMediaElement(el: HTMLMediaElement): void;
    detachMediaElement(): void;
    load(): void;
    unload(): void;
    play(): Promise<void>;
    pause(): void;
    destroy(): void;
    /** mpegts.js statistics; undefined for native HLS. */
    statisticsInfo?: any;
    /** mpegts.js media info; undefined for native HLS. */
    mediaInfo?: any;
}

/** iPhone, iPod and iPad (iPadOS reports itself as a Mac with touch support). */
export function isAppleMobile(): boolean {
    const ua = navigator.userAgent || '';
    return /iPad|iPhone|iPod/.test(ua) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1);
}

/** True when the app runs from the iOS home screen (PWA). */
export function isIosStandalone(): boolean {
    return navigator.standalone === true;
}

let nativeHlsDecision: boolean | null = null;

/**
 * Whether server streams should be played as native HLS rather than through mpegts.js.
 * iPhone has no MSE for MPEG-TS; iPad has MSE but native HLS also gives AirPlay, Picture-in-Picture
 * and background audio, so every Apple mobile device uses HLS.
 */
export function useNativeHls(): boolean {
    if (nativeHlsDecision !== null) return nativeHlsDecision;
    const probe = document.createElement('video');
    const canHls = probe.canPlayType('application/vnd.apple.mpegurl') !== '';
    const hasMse = typeof mpegts !== 'undefined' && mpegts.isSupported();
    nativeHlsDecision = canHls && (isAppleMobile() || !hasMse);
    return nativeHlsDecision;
}

/** Whether this browser can play server streams at all (MSE or native HLS). */
export function canPlayServerStreams(): boolean {
    return useNativeHls() || (typeof mpegts !== 'undefined' && mpegts.isSupported());
}

/** /stream?query -> /hls/stream.m3u8?query (same parameters, HLS output). Other URLs are kept. */
export function toHlsUrl(url: string): string {
    const m = /^(?:https?:\/\/[^/]+)?\/stream\?(.*)$/.exec(url);
    return m ? `/hls/stream.m3u8?${m[1]}` : url;
}

/**
 * URL for a live channel on devices that need HLS: the "redirect" profile plays the upstream URL
 * directly elsewhere, but iOS cannot play raw MPEG-TS, so it goes through the server's remux.
 */
export function hlsUrlForChannel(upstreamUrl: string, profileId: string, userAgentId: string, mediaType = 'live'): string {
    const q = new URLSearchParams({ url: upstreamUrl, profileId, userAgentId, mediaType });
    return `/hls/stream.m3u8?${q.toString()}`;
}

const EVENTS = {
    get ERROR(): string { return typeof mpegts !== 'undefined' ? mpegts.Events.ERROR : 'error'; },
    get MEDIA_INFO(): string { return typeof mpegts !== 'undefined' ? mpegts.Events.MEDIA_INFO : 'media_info'; },
};

/** Native HLS playback with the mpegts.js-like surface used by the app. */
class NativeHlsPlayer implements StreamPlayer {
    private el: HTMLMediaElement | null = null;
    private listeners = new Map<string, Array<(...args: any[]) => void>>();
    private readonly onError = () => {
        const err = this.el?.error;
        // Map media errors to the mpegts.js error types callers retry on.
        const type = err && err.code === MediaError.MEDIA_ERR_NETWORK ? 'NetworkError' : 'MediaError';
        this.emit(EVENTS.ERROR, type, err?.message || `code ${err?.code ?? '?'}`);
    };
    private readonly onMetadata = () => this.emit(EVENTS.MEDIA_INFO, {});

    constructor(private readonly url: string) {}

    statisticsInfo = undefined;
    mediaInfo = undefined;

    on(event: string, listener: (...args: any[]) => void): void {
        const list = this.listeners.get(event) || [];
        list.push(listener);
        this.listeners.set(event, list);
    }

    private emit(event: string, ...args: any[]): void {
        for (const l of this.listeners.get(event) || []) l(...args);
    }

    attachMediaElement(el: HTMLMediaElement): void {
        this.el = el;
        el.addEventListener('error', this.onError);
        el.addEventListener('loadedmetadata', this.onMetadata);
        el.setAttribute('playsinline', '');
        el.setAttribute('webkit-playsinline', '');
    }

    detachMediaElement(): void {
        if (!this.el) return;
        this.el.removeEventListener('error', this.onError);
        this.el.removeEventListener('loadedmetadata', this.onMetadata);
        this.el = null;
    }

    load(): void {
        if (!this.el) return;
        this.el.src = this.url;
        this.el.load();
    }

    unload(): void {
        if (!this.el) return;
        this.el.pause();
        this.el.removeAttribute('src');
        this.el.load();
    }

    play(): Promise<void> {
        return this.el ? this.el.play() : Promise.resolve();
    }

    pause(): void {
        this.el?.pause();
    }

    destroy(): void {
        this.unload();
        this.detachMediaElement();
        this.listeners.clear();
    }
}

/**
 * Creates the player for a server stream URL (/stream?...). On devices that need it, the URL is
 * switched to the HLS endpoint; elsewhere this is mpegts.createPlayer as before.
 */
export function createStreamPlayer(url: string, config: Record<string, any>, isLive = true): StreamPlayer {
    if (useNativeHls()) {
        console.log(`[STREAM_PLAYER] Using native HLS for ${url}`);
        return new NativeHlsPlayer(toHlsUrl(url));
    }
    return mpegts.createPlayer({ type: 'mse', isLive, url }, config);
}
