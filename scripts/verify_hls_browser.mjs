#!/usr/bin/env node

import fs from "node:fs";
import path from "node:path";
import process from "node:process";
import { fileURLToPath } from "node:url";
import { chromium } from "../web/node_modules/playwright-core/index.mjs";

const scriptDirectory = path.dirname(fileURLToPath(import.meta.url));
const repositoryRoot = path.resolve(scriptDirectory, "..");

function argument(name, fallback = "") {
  const index = process.argv.indexOf(`--${name}`);
  return index >= 0 && index + 1 < process.argv.length
    ? process.argv[index + 1]
    : fallback;
}

const masterURL = argument("master");
const reportPath = argument("report");
const chromePath = argument(
  "chrome",
  process.platform === "win32"
    ? "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe"
    : "/usr/bin/google-chrome",
);
const timeoutMilliseconds = Number(argument("timeout-ms", "20000"));
const ignoreHTTPSErrors = process.argv.includes("--ignore-https-errors");

if (!masterURL || !reportPath) {
  console.error(
    "Usage: node scripts/verify_hls_browser.mjs --master <url> --report <path> [--chrome <path>] [--timeout-ms 20000]",
  );
  process.exit(2);
}

const origin = new URL(masterURL).origin;
const hlsScript = path.join(
  repositoryRoot,
  "web",
  "node_modules",
  "hls.js",
  "dist",
  "hls.min.js",
);
if (!fs.existsSync(chromePath)) {
  throw new Error(`Chrome executable not found: ${chromePath}`);
}
if (!fs.existsSync(hlsScript)) {
  throw new Error(`hls.js browser bundle not found: ${hlsScript}`);
}

const startedAt = Date.now();
const report = {
  masterURL,
  startedAt: new Date(startedAt).toISOString(),
  requests: [],
  responses: [],
  console: [],
  pageErrors: [],
  result: undefined,
};

const browser = await chromium.launch({
  executablePath: chromePath,
  headless: true,
  args: [
    "--autoplay-policy=no-user-gesture-required",
    "--disable-background-media-suspend",
    "--disable-features=HardwareMediaKeyHandling",
    "--mute-audio",
  ],
});

try {
  const context = await browser.newContext({ bypassCSP: true, ignoreHTTPSErrors });
  const page = await context.newPage();
  page.on("request", (request) => {
    const url = request.url();
    if (url.includes(".m3u8") || /(?:segment-|audio-)\d+/.test(url)) {
      report.requests.push({
        atMs: Date.now() - startedAt,
        method: request.method(),
        url,
      });
    }
  });
  page.on("response", (response) => {
    const url = response.url();
    if (url.includes(".m3u8") || /(?:segment-|audio-)\d+/.test(url)) {
      report.responses.push({
        atMs: Date.now() - startedAt,
        status: response.status(),
        url,
      });
    }
  });
  page.on("console", (message) => {
    report.console.push({
      atMs: Date.now() - startedAt,
      type: message.type(),
      text: message.text(),
    });
  });
  page.on("pageerror", (error) => {
    report.pageErrors.push({
      atMs: Date.now() - startedAt,
      message: error.message,
    });
  });

  await page.goto(origin, { waitUntil: "domcontentloaded" });
  await page.addScriptTag({ path: hlsScript });
  const outcome = await page.evaluate(
    async ({ source, timeoutMs }) => {
      document.body.replaceChildren();
      const video = document.createElement("video");
      video.muted = true;
      video.autoplay = true;
      video.playsInline = true;
      document.body.append(video);

      const events = [];
      const snapshot = (name, details = {}) => {
        const ranges = [];
        for (let index = 0; index < video.buffered.length; index++) {
          ranges.push({
            start: video.buffered.start(index),
            end: video.buffered.end(index),
          });
        }
        const playbackQuality = video.getVideoPlaybackQuality?.();
        events.push({
          atMs: performance.now(),
          name,
          currentTime: video.currentTime,
          readyState: video.readyState,
          paused: video.paused,
          ended: video.ended,
          duration: video.duration,
          videoWidth: video.videoWidth,
          videoHeight: video.videoHeight,
          totalVideoFrames: playbackQuality?.totalVideoFrames,
          droppedVideoFrames: playbackQuality?.droppedVideoFrames,
          buffered: ranges,
          ...details,
        });
      };

      for (const name of [
        "loadedmetadata",
        "loadeddata",
        "canplay",
        "playing",
        "waiting",
        "stalled",
        "error",
      ]) {
        video.addEventListener(name, () => snapshot(`media:${name}`));
      }

      if (!globalThis.Hls?.isSupported()) {
        return { ok: false, reason: "hls.js/MSE is unavailable", events };
      }

      const hls = new globalThis.Hls({
        enableWorker: true,
        lowLatencyMode: false,
        startLevel: 0,
        startPosition: 0,
        maxBufferLength: 8,
        maxMaxBufferLength: 8,
        manifestLoadingTimeOut: 30_000,
        levelLoadingTimeOut: 30_000,
        fragLoadingTimeOut: 60_000,
      });
      const trackedEvents = [
        "hlsManifestParsed",
        "hlsLevelUpdated",
        "hlsFragLoaded",
        "hlsFragBuffered",
        "hlsBufferAppended",
        "hlsError",
      ];
      for (const name of trackedEvents) {
        hls.on(name, (_event, data = {}) => {
          snapshot(name, {
            lane: data.id,
            fatal: Boolean(data.fatal),
            type: data.type,
            details: data.details,
            reason: data.reason,
            sequence: data.frag?.sn,
            start: data.frag?.start,
            startPTS: data.frag?.startPTS,
            endPTS: data.frag?.endPTS,
            level: data.level,
          });
        });
      }

      hls.attachMedia(video);
      hls.loadSource(source);
      const deadline = performance.now() + timeoutMs;
      let firstAdvancingTime;
      let firstAdvancingFrames;
      while (performance.now() < deadline) {
        // play() stays pending until a playable range exists, so awaiting it
        // would bypass the deadline.
        void video.play().catch(() => {});
        if (video.currentTime > 0.25 && !video.paused) {
          firstAdvancingTime ??= video.currentTime;
          firstAdvancingFrames ??=
            video.getVideoPlaybackQuality?.().totalVideoFrames ?? 0;
          await new Promise((resolve) => setTimeout(resolve, 750));
          const currentFrames =
            video.getVideoPlaybackQuality?.().totalVideoFrames ?? 0;
          if (
            video.currentTime > firstAdvancingTime + 0.25 &&
            currentFrames >= firstAdvancingFrames + 3 &&
            video.readyState >= HTMLMediaElement.HAVE_FUTURE_DATA &&
            !video.ended
          ) {
            snapshot("verification:playable");
            hls.destroy();
            return { ok: true, events };
          }
        }
        const fatal = events.find(
          (event) => event.name === "hlsError" && event.fatal,
        );
        if (fatal) {
          hls.destroy();
          return { ok: false, reason: "fatal hls.js error", fatal, events };
        }
        await new Promise((resolve) => setTimeout(resolve, 100));
      }
      snapshot("verification:timeout");
      hls.destroy();
      return {
        ok: false,
        reason: "no advancing playable A/V buffer before the deadline",
        events,
      };
    },
    { source: masterURL, timeoutMs: timeoutMilliseconds },
  );
  report.result = outcome;
} finally {
  report.finishedAt = new Date().toISOString();
  fs.mkdirSync(path.dirname(path.resolve(reportPath)), { recursive: true });
  fs.writeFileSync(reportPath, `${JSON.stringify(report, null, 2)}\n`);
  await browser.close();
}

if (!report.result?.ok) {
  console.error(report.result?.reason || "Browser playback verification failed");
  process.exit(1);
}
console.log("PASS: Chromium produced an advancing playable HLS buffer");
