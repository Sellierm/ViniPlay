// Libraries loaded with <script> tags in index.html, and the Android WebView bridge.

declare const mpegts: any;
declare const Hls: any;
declare const Fuse: any;
declare const GridStack: any;
declare const cast: any;
declare const chrome: any;

/** Bridge injected by the Android app's WebView (android/app). Absent in browsers and on iOS. */
interface ViniAndroidBridge {
  [method: string]: ((...args: any[]) => any) | undefined;
}

interface Window {
  ViniAndroid?: ViniAndroidBridge;
  __onGCastApiAvailable?: (isAvailable: boolean) => void;
  [key: string]: any;
}

// Vendor-prefixed fullscreen APIs (Safari / iOS).
interface Document {
  webkitFullscreenEnabled?: boolean;
  webkitFullscreenElement?: Element | null;
  webkitExitFullscreen?: () => Promise<void> | void;
}
interface HTMLElement {
  webkitRequestFullscreen?: () => Promise<void> | void;
}
interface HTMLVideoElement {
  webkitEnterFullscreen?: () => void;
  webkitSupportsFullscreen?: boolean;
  webkitDisplayingFullscreen?: boolean;
}
interface Navigator {
  /** Brave exposes navigator.brave.isBrave(). */
  brave?: { isBrave(): Promise<boolean> };
  /** iOS Safari: true when running as a home-screen web app. */
  standalone?: boolean;
}
