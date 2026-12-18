/**
 * The one remote web surface for `remoteWeb: "host-view"` hosts: a Website,
 * a web Widget or YouTube, at the root of a presentation or inside a Layout
 * zone.
 *
 * The page runs in the host's isolated remote web process. The host returns
 * a render target:
 *   - `media-uri`: the runtime shows the stream in its own <video>, so Layout
 *     clipping, z-order, transitions, transforms and preview capture work
 *     exactly as for other media;
 *   - `host-layer`: the host shows its own view at the viewport this surface
 *     reports. The runtime keeps a transparent placeholder in its layout;
 *   - `frame-uri`: the runtime opens the host's single-use isolation
 *     document in an <iframe> of its own, so the page is clipped, transformed
 *     and faded like other media. The runtime never scripts that document.
 *
 * Policy stays here, on the runtime clock: the load timeout, interval
 * reloads, fallback, completion and evidence. The host only reports what its
 * page did.
 */
import type {
  RemoteWebEventV1,
  RemoteWebRenderTargetV1,
  RemoteWebViewportV1,
  RuntimeRemoteWebSpecV1,
} from "../host/contract";
import { TimerGroup } from "../clock/scheduler";
import type { RemoteWebPort } from "../remote-web/port";
import { YOUTUBE_MIN_EDGE, normalizeFailureBehavior } from "../remote-web/spec";
import type {
  MediaSurface,
  SurfaceEnvironment,
  SurfaceReadiness,
} from "./surface";
import { showFallbackImage, showWebsitePlaceholder } from "./website-failure";

/** A media-URI stream that shows no frame this long has stalled. The host
 * repeats the last frame of a still page every second. */
export const STREAM_STALL_MS = 5_000;
const DEFAULT_WEBSITE_RETRY_SECONDS = 30;
const MAX_WEBSITE_RETRY_SECONDS = 3600;
const WEBSITE_ACCESS_ERRORS = new Set([
  "connection_failure",
  "dns_failure",
  "http_error",
  "load_failed",
  "load_timeout",
  "offline",
  "unknown_webview_error",
]);
const MAX_EDGE = 3840;
const MIN_EDGE = 16;

export interface RemoteWebSurfaceOptions {
  spec: RuntimeRemoteWebSpecV1;
  audioEnabled: boolean;
  port: RemoteWebPort;
  env: SurfaceEnvironment;
}

export class HostRemoteWebSurface implements MediaSurface {
  readonly element: HTMLDivElement;
  private readonly spec: RuntimeRemoteWebSpecV1;
  private readonly env: SurfaceEnvironment;
  private readonly port: RemoteWebPort;
  private readonly audioEnabled: boolean;
  private readonly timers: TimerGroup;
  private readonly loadTimer: TimerGroup;
  private readonly retryTimer: TimerGroup;
  private readonly retryIntervalMs: number;
  private readonly key: string;
  private surfaceId: string | null = null;
  private video: HTMLVideoElement | null = null;
  private frame: HTMLIFrameElement | null = null;
  private targetUri: string | null = null;
  private sourceReady = false;
  private hostLayer = false;
  /** The page draws in a frame of this element (`frame-uri`). */
  private inDocument = false;
  private frameCallback: number | null = null;
  private resize: ResizeObserver | null = null;
  private lastViewport = "";
  private lastFrameAt = 0;
  private loaded = false;
  /** The host saw only a frame load for the page now shown. */
  private unverifiable = false;
  private streamReady = false;
  /** At least one usable frame reached this element (or the host layer shows the page). */
  private hasVisibleContent = false;
  private shown = false;
  private failed = false;
  private attempt = 0;
  private retryFallback: HTMLDivElement | null = null;
  /** A still-live verified document can remain visible until its host reloads. */
  private retryExistingFrame = false;
  private disposed = false;
  private resolveReady: ((readiness?: SurfaceReadiness) => void) | null = null;
  private rejectReady: ((reason: Error) => void) | null = null;

  constructor(options: RemoteWebSurfaceOptions) {
    this.spec = options.spec;
    this.env = options.env;
    this.port = options.port;
    this.audioEnabled = options.audioEnabled;
    this.timers = new TimerGroup(this.env.clock);
    this.loadTimer = new TimerGroup(this.env.clock);
    this.retryTimer = new TimerGroup(this.env.clock);
    const interval = this.spec.presentation.retryIntervalSeconds;
    this.retryIntervalMs =
      1_000 *
      (typeof interval === "number" &&
      Number.isInteger(interval) &&
      interval >= 0
        ? Math.min(interval, MAX_WEBSITE_RETRY_SECONDS)
        : DEFAULT_WEBSITE_RETRY_SECONDS);
    this.key = JSON.stringify(this.spec.content);
    const container = document.createElement("div");
    container.className = "tc-remote-web";
    container.style.position = "relative";
    container.style.width = "100%";
    container.style.height = "100%";
    container.style.overflow = "hidden";
    container.style.background =
      this.spec.content.kind === "page"
        ? this.spec.content.backgroundColor
        : "#000";
    this.element = container;
  }

  prepare(): Promise<void | SurfaceReadiness> {
    const ready = new Promise<void | SurfaceReadiness>((resolve, reject) => {
      this.resolveReady = resolve;
      this.rejectReady = reject;
    });
    this.startLoad();
    return ready;
  }

  private startLoad(): void {
    this.attempt++;
    this.failed = false;
    this.loadTimer.after(
      this.spec.presentation.loadTimeoutSeconds * 1_000,
      () => this.fail("load timeout", true),
    );
    void this.open();
  }

  /** Settle a still-pending prepare: content shows, or it never can. */
  private settleReady(error: Error | null, readiness?: SurfaceReadiness): void {
    const resolve = this.resolveReady;
    const reject = this.rejectReady;
    this.resolveReady = null;
    this.rejectReady = null;
    if (!resolve || !reject) return;
    if (error) reject(error);
    else resolve(readiness);
  }

  activate(): Promise<void> {
    this.shown = true;
    if ((this.retryFallback || this.retryExistingFrame) && this.failed)
      this.scheduleRetry();
    if (this.surfaceId !== null && !this.retryFallback) {
      this.port.setVisible(this.surfaceId, true);
      this.port.setMuted(this.surfaceId, !this.audioEnabled || this.failed);
    }
    return Promise.resolve();
  }

  /** Hidden or leaving: silent at once. */
  pause(): void {
    this.shown = false;
    this.retryTimer.cancelAll();
    if (this.surfaceId !== null) {
      this.port.setMuted(this.surfaceId, true);
      this.port.setVisible(this.surfaceId, false);
    }
  }

  seek(): Promise<void> {
    return Promise.resolve();
  }

  dispose(): void {
    if (this.disposed) return;
    this.disposed = true;
    this.timers.cancelAll();
    this.loadTimer.cancelAll();
    this.retryTimer.cancelAll();
    this.resize?.disconnect();
    this.releaseVideo();
    this.clearRetryFallback();
    this.releaseFrame();
    if (this.surfaceId !== null) {
      const presentation = this.spec.presentation;
      // A frame target's page lives in this element, which is going away:
      // there is nothing left to keep warm.
      this.port.release(
        this.surfaceId,
        presentation.lifecycle === "keep_warm" &&
          !this.failed &&
          !this.inDocument
          ? { key: this.key, warmMs: presentation.warmSeconds * 1_000 }
          : null,
      );
    }
  }

  /** Mounted state for diagnostics and the conformance probe. */
  describe(): Record<string, unknown> {
    return {
      surfaceId: this.surfaceId,
      loaded: this.loaded,
      unverifiable: this.unverifiable,
      streamReady: this.streamReady,
      failed: this.failed,
    };
  }

  private viewport(): RemoteWebViewportV1 {
    const rect = this.element.getBoundingClientRect();
    // The layout size, before CSS transforms: the page renders at the size
    // of its box, and the compositor applies rotation and scale.
    let width = this.element.clientWidth || rect.width || 1920;
    let height = this.element.clientHeight || rect.height || 1080;
    const scale = Math.max(1, Math.min(globalThis.devicePixelRatio || 1, 4));
    const largest = Math.max(width * scale, height * scale);
    const fit = largest > MAX_EDGE ? MAX_EDGE / largest : 1;
    width = Math.max(MIN_EDGE, Math.round(width * fit));
    height = Math.max(MIN_EDGE, Math.round(height * fit));
    return {
      x: Math.round(rect.left),
      y: Math.round(rect.top),
      width,
      height,
      deviceScale: scale,
    };
  }

  private async open(): Promise<void> {
    const attempt = this.attempt;
    const listener = (event: RemoteWebEventV1) => {
      // The port records events that arrive before the create reply.
      if (attempt === this.attempt && event.surfaceId === this.surfaceId)
        this.onEvent(event);
    };
    const adopted = this.port.adopt(this.key, listener);
    if (adopted) {
      this.surfaceId = adopted.surfaceId;
      this.loaded = adopted.loaded;
      this.unverifiable = adopted.unverifiable;
      this.port.updateViewport(adopted.surfaceId, this.viewport());
      this.sourceReady = adopted.streamReady;
      if (adopted.target) this.setTarget(adopted.target);
      this.maybeReady();
      return;
    }
    const viewport = this.viewport();
    const content = this.spec.content;
    if (
      content.kind === "youtube" &&
      (viewport.width < YOUTUBE_MIN_EDGE || viewport.height < YOUTUBE_MIN_EDGE)
    ) {
      // YouTube's embedded player needs at least 200 x 200 pixels.
      this.fail("youtube_too_small");
      return;
    }
    const { state, result } = await this.port.create(
      {
        content,
        viewport,
        muted: true,
        visible: this.shown && !this.retryFallback,
      },
      listener,
    );
    if (this.disposed || this.failed || attempt !== this.attempt) {
      if (result.ok) this.port.release(state.surfaceId, null);
      return;
    }
    if (!result.ok) {
      this.fail(
        result.code,
        this.retryFallback !== null && result.code === "unavailable",
      );
      return;
    }
    this.surfaceId = state.surfaceId;
    this.lastViewport = JSON.stringify(viewport);
    if (state.failed) {
      this.fail(state.failed, WEBSITE_ACCESS_ERRORS.has(state.failed));
      return;
    }
    this.sourceReady = this.sourceReady || state.streamReady;
    this.setTarget(result.target);
    // Events that arrived before the create reply resolved.
    if (state.loaded && !this.loaded) this.unverifiable = state.unverifiable;
    this.loaded = this.loaded || state.loaded;
    this.maybeReady();
  }

  private setTarget(target: RemoteWebRenderTargetV1): void {
    if (target.kind === "host-layer") {
      this.hostLayer = true;
      this.streamReady = this.sourceReady;
      this.attach(null);
    } else if (target.kind === "frame-uri") {
      this.inDocument = true;
      this.streamReady = this.sourceReady;
      if (this.streamReady) this.hasVisibleContent = true;
      this.attachFrame(target.uri);
    } else {
      this.targetUri = target.uri;
      this.attach(this.sourceReady ? target.uri : null);
    }
  }

  /** Shows the stream (a media URI) or keeps a placeholder (a host layer). */
  private attach(uri: string | null): void {
    if (uri !== null) {
      const video = document.createElement("video");
      video.muted = true; // the stream has no audio; the page's audio is the host's
      video.autoplay = true;
      video.playsInline = true;
      video.disablePictureInPicture = true;
      video.style.width = "100%";
      video.style.height = "100%";
      video.style.objectFit = "fill";
      video.style.display = "block";
      video.addEventListener("error", () => {
        if (this.video === video) this.fail("stream_failed");
      });
      video.src = uri;
      this.element.prepend(video);
      this.video = video;
      this.watchFrames();
      void video.play().catch(() => undefined);
    }
    if (!this.resize) {
      this.resize = new ResizeObserver(() => this.sendViewport());
      this.resize.observe(this.element);
    }
  }

  /**
   * Opens the host's isolation document. No sandbox attribute: the host
   * serves the document with its own policy, and an attributed navigation
   * would bypass the host's service worker. The runtime never reads it.
   */
  private attachFrame(uri: string): void {
    const frame = document.createElement("iframe");
    frame.src = uri;
    frame.title = "";
    frame.setAttribute("aria-hidden", "true");
    frame.tabIndex = -1;
    frame.style.width = "100%";
    frame.style.height = "100%";
    frame.style.border = "0";
    frame.style.display = "block";
    frame.style.background = "transparent";
    this.releaseFrame();
    // A retry overlay stays above preroll until the host reports readiness.
    this.element.prepend(frame);
    this.frame = frame;
    if (!this.resize) {
      this.resize = new ResizeObserver(() => this.sendViewport());
      this.resize.observe(this.element);
    }
  }

  private releaseFrame(): void {
    if (!this.frame) return;
    this.frame.remove();
    this.frame = null;
  }

  private sendViewport(): void {
    if (this.surfaceId === null || this.disposed) return;
    const viewport = this.viewport();
    const key = JSON.stringify(viewport);
    if (key === this.lastViewport) return;
    this.lastViewport = key;
    this.port.updateViewport(this.surfaceId, viewport);
  }

  private watchFrames(): void {
    const video = this.video;
    if (!video) return;
    const onFrame = () => {
      if (this.disposed || this.video !== video || this.failed) return;
      this.lastFrameAt = this.env.clock.monotonicNow();
      // A usable frame reached this element: `last_success` must keep it.
      this.hasVisibleContent = true;
      if (!this.streamReady) {
        this.streamReady = true;
        this.maybeReady();
      }
      if (typeof video.requestVideoFrameCallback === "function") {
        this.frameCallback = video.requestVideoFrameCallback(onFrame);
      }
    };
    if (typeof video.requestVideoFrameCallback === "function") {
      this.frameCallback = video.requestVideoFrameCallback(onFrame);
    } else {
      video.addEventListener("timeupdate", onFrame);
    }
    this.timers.every(1_000, () => {
      if (
        this.streamReady &&
        !this.failed &&
        this.env.clock.monotonicNow() - this.lastFrameAt > STREAM_STALL_MS
      ) {
        this.fail("stream_stalled");
      }
    });
  }

  private releaseVideo(): void {
    const video = this.video;
    if (!video) return;
    if (
      this.frameCallback !== null &&
      typeof video.cancelVideoFrameCallback === "function"
    ) {
      video.cancelVideoFrameCallback(this.frameCallback);
    }
    video.pause();
    video.removeAttribute("src");
    video.load();
    video.remove();
    this.video = null;
    this.frameCallback = null;
  }

  private onEvent(event: RemoteWebEventV1): void {
    if (this.disposed) return;
    switch (event.kind) {
      case "loaded":
        this.unverifiable = event.presentation === "unverifiable";
        if (
          this.loaded &&
          this.shown &&
          !this.failed &&
          !this.retryFallback &&
          !this.retryExistingFrame
        ) {
          // A later load of the same surface (an interval reload): the
          // reference player reports it as a website recovery.
          this.env.sink.websiteRecovered(this.unverifiable);
          return;
        }
        this.loaded = true;
        this.maybeReady();
        return;
      case "stream-ready":
        this.sourceReady = true;
        if (this.targetUri !== null && this.video === null) {
          this.attach(this.targetUri);
        } else if (this.hostLayer || this.inDocument) {
          // The host shows the page at our viewport, or in our frame; that
          // is our content.
          this.hasVisibleContent = true;
          this.streamReady = true;
          this.maybeReady();
        }
        return;
      case "media-ended":
        if (this.spec.presentation.playUntilEnd && this.shown) {
          this.env.sink.ended("ended");
        }
        return;
      case "navigation-blocked":
        // A blocked navigation replaces the page in our own frame with the
        // engine's error document: there is no earlier page left to keep.
        if (this.inDocument) {
          this.hasVisibleContent = false;
          this.retryExistingFrame = false;
          this.retryTimer.cancelAll();
          this.failed = false; // Even a previously failed frame lost its old page.
        }
        this.fail(event.code ?? event.kind);
        return;
      case "process-terminated":
        this.fail(event.code ?? event.kind);
        return;
      case "failed":
        this.fail(
          event.code ?? event.kind,
          WEBSITE_ACCESS_ERRORS.has(event.code ?? ""),
        );
        return;
      case "recovered":
        return;
    }
  }

  private maybeReady(): void {
    if (!this.loaded || !this.streamReady || this.failed || this.disposed)
      return;
    if (!this.resolveReady && !this.retryFallback && !this.retryExistingFrame)
      return;
    this.loadTimer.cancelAll();
    const retryRecovered =
      this.retryFallback !== null || this.retryExistingFrame;
    this.retryExistingFrame = false;
    this.clearRetryFallback();
    if (retryRecovered && this.shown && this.surfaceId !== null) {
      this.port.setVisible(this.surfaceId, true);
      this.port.setMuted(this.surfaceId, !this.audioEnabled);
    }
    if (this.port.takeRecovery() || retryRecovered)
      this.env.sink.websiteRecovered(this.unverifiable);
    this.scheduleReload();
    this.settleReady(null, this.unverifiable ? { unverifiable: true } : {});
  }

  private scheduleReload(): void {
    const interval = this.spec.presentation.reloadIntervalSeconds;
    if (!interval || this.surfaceId === null) return;
    const surfaceId = this.surfaceId;
    this.timers.every(interval * 1_000, () => {
      if (!this.failed) this.port.reload(surfaceId);
    });
  }

  private fail(reason: string, retryable = false): void {
    if (this.failed || this.disposed) return;
    this.failed = true;
    this.loadTimer.cancelAll();
    this.timers.cancelAll();
    const presentation = this.spec.presentation;
    const behavior = normalizeFailureBehavior(presentation.failureBehavior);
    if (
      retryable &&
      this.retryIntervalMs > 0 &&
      this.spec.content.kind === "page" &&
      behavior !== "skip"
    ) {
      if (
        behavior === "last_success" &&
        this.frame &&
        this.hasVisibleContent &&
        ((this.loaded && !this.unverifiable) || this.retryExistingFrame)
      ) {
        // Keep the original host document and its handle: destroying or
        // reparenting an iframe destroys precisely the state we want to keep.
        if (!this.retryExistingFrame) this.env.sink.websiteFailed(reason, true);
        this.retryExistingFrame = true;
        this.settleReady(null, { websiteFallback: true });
        if (this.shown) this.scheduleRetry();
      } else {
        this.showRetryFallback(reason, behavior);
      }
      return;
    }
    this.retryExistingFrame = false;
    this.retryTimer.cancelAll();
    this.clearRetryFallback();
    if (behavior === "last_success" && this.hasVisibleContent) {
      // The last rendered frame stays on screen, as on Android: report the
      // failure without finishing the item, and never release the video
      // that shows it. A still-pending prepare resolves: content shows.
      this.env.sink.websiteFailed(reason, true);
      this.settleReady(null, { websiteFallback: true });
      return;
    }
    if (this.surfaceId !== null) this.port.setMuted(this.surfaceId, true);
    this.releaseVideo();
    this.releaseFrame();
    if (behavior === "fallback_image" && presentation.fallbackSrc) {
      const image = showFallbackImage(this.element, presentation.fallbackSrc);
      this.env.sink.websiteFailed(reason, true);
      image.onload = () => {
        if (this.disposed) return;
        this.env.sink.fallbackShown();
        this.settleReady(null, { websiteFallback: true });
      };
      image.onerror = () => {
        if (this.disposed) return;
        // The promised fallback cannot be shown: fail deterministically
        // instead of waiting for a fallback that never arrives.
        this.settleReady(new Error("fallback_unavailable"));
      };
      return;
    }
    if (behavior === "placeholder" || behavior === "last_success") {
      // `last_success` before the first usable frame follows the
      // reference player: a placeholder, never an empty surface.
      showWebsitePlaceholder(this.element);
    } else {
      // `skip`: report the failure and let the item finish.
      this.element.replaceChildren();
    }
    this.env.sink.websiteFailed(reason, false);
    this.settleReady(new Error(reason));
  }

  private showRetryFallback(
    reason: string,
    behavior: ReturnType<typeof normalizeFailureBehavior>,
  ): void {
    if (!this.retryFallback) {
      const fallback = document.createElement("div");
      fallback.style.position = "absolute";
      fallback.style.inset = "0";
      fallback.style.background = this.element.style.background;
      this.retryFallback = fallback;
      this.element.appendChild(fallback);
      if (behavior === "last_success" && this.hasVisibleContent && this.video) {
        this.video.pause();
        if (this.frameCallback !== null)
          this.video.cancelVideoFrameCallback?.(this.frameCallback);
        fallback.appendChild(this.video);
        this.video = null;
        this.frameCallback = null;
      } else if (
        behavior === "fallback_image" &&
        this.spec.presentation.fallbackSrc
      ) {
        const image = showFallbackImage(
          fallback,
          this.spec.presentation.fallbackSrc,
        );
        image.onload = () => {
          if (this.retryFallback === fallback && !this.disposed)
            this.env.sink.fallbackShown();
        };
        image.onerror = () => {
          if (this.retryFallback === fallback && !this.disposed)
            showWebsitePlaceholder(fallback);
        };
      } else {
        showWebsitePlaceholder(fallback);
      }
      this.env.sink.websiteFailed(reason, true);
    }
    this.releaseVideo();
    this.releaseFrame();
    this.inDocument = false;
    this.unverifiable = false;
    if (this.surfaceId !== null) this.port.release(this.surfaceId, null);
    this.surfaceId = null;
    this.targetUri = null;
    this.sourceReady = false;
    this.hostLayer = false;
    this.loaded = false;
    this.streamReady = false;
    this.hasVisibleContent = false;
    this.settleReady(null, { websiteFallback: true });
    if (this.shown) this.scheduleRetry();
  }

  private scheduleRetry(): void {
    this.retryTimer.cancelAll();
    this.retryTimer.after(this.retryIntervalMs, () => {
      if (this.retryExistingFrame && this.surfaceId !== null) {
        this.failed = false;
        this.loaded = false;
        this.loadTimer.after(
          this.spec.presentation.loadTimeoutSeconds * 1_000,
          () => this.fail("load timeout", true),
        );
        this.port.reload(this.surfaceId);
      } else {
        this.startLoad();
      }
    });
  }

  private clearRetryFallback(): void {
    const fallback = this.retryFallback;
    if (!fallback) return;
    this.retryFallback = null;
    const video = fallback.querySelector("video");
    if (video) {
      video.removeAttribute("src");
      video.load();
    }
    fallback.remove();
  }
}
