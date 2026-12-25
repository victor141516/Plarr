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

const scenarioPath = argument("scenario");
const reportPath = argument("report");
const chromePath = argument(
  "chrome",
  process.platform === "win32"
    ? "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe"
    : "/usr/bin/google-chrome",
);
const timeoutMilliseconds = Number(argument("timeout-ms", "20000"));

if (!scenarioPath || !reportPath) {
  console.error(
    "Usage: node scripts/verify_hls_transitions.mjs --scenario <json> --report <json> [--chrome <path>]",
  );
  process.exit(2);
}

const scenario = JSON.parse(fs.readFileSync(scenarioPath, "utf8"));
if (!Array.isArray(scenario.steps) || scenario.steps.length === 0) {
  throw new Error("Transition scenario must contain at least one step");
}
if (!fs.existsSync(chromePath)) {
  throw new Error(`Chrome executable not found: ${chromePath}`);
}
const hlsScript = path.join(
  repositoryRoot,
  "web",
  "node_modules",
  "hls.js",
  "dist",
  "hls.min.js",
);
if (!fs.existsSync(hlsScript)) {
  throw new Error(`hls.js browser bundle not found: ${hlsScript}`);
}

const origin = new URL(
  scenario.steps.find((step) => step.url)?.url,
).origin;
const startedAt = Date.now();
const report = {
  name: scenario.name,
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
  const context = await browser.newContext({ bypassCSP: true });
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
  report.result = await page.evaluate(
    async ({ steps, timeoutMs }) => {
      document.body.replaceChildren();
      const video = document.createElement("video");
      video.muted = true;
      video.autoplay = true;
      video.playsInline = true;
      document.body.append(video);

      const transitions = [];
      let hls;
      let currentURL;
      let activeTransition;
      let activeInstanceID = 0;
      let nextInstanceID = 0;
      let separateAudio = false;
      let laneSamples = { main: [], audio: [] };

      for (const name of ["playing", "waiting", "stalled", "pause", "error"]) {
        video.addEventListener(name, () => {
          activeTransition?.mediaEvents.push({
            atMs: performance.now(),
            name,
            currentTime: video.currentTime,
            readyState: video.readyState,
          });
        });
      }

      const sourceState = () => {
        if (!currentURL) return undefined;
        const parsed = new URL(currentURL);
        return {
          instanceID: activeInstanceID,
          generation: parsed.searchParams.get("generation"),
          quality: parsed.searchParams.get("quality") || "original",
          color: parsed.searchParams.get("color"),
          audio: parsed.searchParams.get("audio"),
          activeLevel: hls?.currentLevel,
        };
      };

      const ranges = () => {
        const result = [];
        for (let index = 0; index < video.buffered.length; index++) {
          result.push({
            start: video.buffered.start(index),
            end: video.buffered.end(index),
          });
        }
        return result;
      };

      const waitUntilPlayable = async (transition, expectedRelativeTime) => {
        const deadline = performance.now() + timeoutMs;
        const initialTime = video.currentTime;
        const initialFrames =
          video.getVideoPlaybackQuality?.().totalVideoFrames ?? 0;
        while (performance.now() < deadline) {
          // play() stays pending until a common window is published, so
          // awaiting it would bypass the deadline.
          void video.play().catch(() => {});
          const frames = video.getVideoPlaybackQuality?.().totalVideoFrames ?? 0;
          const fatal = transition.events.find(
            (event) => event.name === "hlsError" && event.fatal,
          );
          if (fatal) {
            throw new Error(
              `${transition.name}: fatal hls.js error ${fatal.details ?? fatal.type}`,
            );
          }
          const advanced =
            video.currentTime >= Math.max(0.25, initialTime + 0.25) &&
            frames >= initialFrames + 3 &&
            video.readyState >= HTMLMediaElement.HAVE_FUTURE_DATA &&
            !video.paused;
          if (advanced) {
            if (
              Number.isFinite(expectedRelativeTime) &&
              Math.abs(video.currentTime - expectedRelativeTime) > 3
            ) {
              throw new Error(
                `${transition.name}: resumed at ${video.currentTime.toFixed(3)} instead of ${expectedRelativeTime.toFixed(3)}`,
              );
            }
            return;
          }
          await new Promise((resolve) => setTimeout(resolve, 100));
        }
        transition.startupWatchdogReached = true;
        throw new Error(`${transition.name}: playback did not resume before deadline`);
      };

      const firstAlignedPair = (minimumMainIndex = 0) => {
        let best;
        for (const main of laneSamples.main.slice(minimumMainIndex)) {
          for (const audio of laneSamples.audio) {
            const overlap = Math.min(main.end, audio.end) - Math.max(main.start, audio.start);
            if (overlap <= 0) continue;
            const delta = Math.abs(main.start - audio.start);
            if (!best || delta < best.delta) best = { main, audio, delta, overlap };
          }
        }
        return best;
      };

      const waitUntilAligned = async (transition, minimumMainIndex) => {
        if (!separateAudio) return { mode: "muxed" };
        const deadline = performance.now() + timeoutMs;
        while (performance.now() < deadline) {
          const pair = firstAlignedPair(minimumMainIndex);
          if (pair) {
            if (pair.delta > 0.1) {
              throw new Error(
                `${transition.name}: first overlapping A/V fragments differ by ${(pair.delta * 1000).toFixed(1)} ms`,
              );
            }
            return {
              mode: "separate",
              startDeltaMs: pair.delta * 1000,
              overlapSeconds: pair.overlap,
              main: pair.main,
              audio: pair.audio,
            };
          }
          await new Promise((resolve) => setTimeout(resolve, 50));
        }
        throw new Error(`${transition.name}: no common A/V fragment interval was buffered`);
      };

      const attachEvents = (instance, transition, instanceID) => {
        for (const name of [
          "hlsManifestParsed",
          "hlsLevelSwitched",
          "hlsFragLoaded",
          "hlsFragBuffered",
          "hlsBufferAppended",
          "hlsError",
        ]) {
          instance.on(name, (_event, data = {}) => {
            const target = activeTransition ?? transition;
            const start = Number(data.frag?.startPTS ?? data.frag?.start);
            const end = Number(
              data.frag?.endPTS ?? start + Number(data.frag?.duration),
            );
            const event = {
              atMs: performance.now(),
              name,
              instanceID,
              fatal: Boolean(data.fatal),
              type: data.type,
              details: data.details,
              lane: data.id,
              sequence: data.frag?.sn,
              start: data.frag?.start,
              startPTS: data.frag?.startPTS,
              endPTS: data.frag?.endPTS,
              level: data.level,
            };
            target.events.push(event);
            if (
              instanceID !== activeInstanceID &&
              (name === "hlsFragBuffered" || name === "hlsLevelSwitched")
            ) {
              target.staleGenerationEvents.push(event);
            }
            if (
              instanceID === activeInstanceID &&
              name === "hlsFragBuffered" &&
              (data.id === "main" || data.id === "audio") &&
              Number.isFinite(start) &&
              Number.isFinite(end) &&
              end > start
            ) {
              laneSamples[data.id].push({
                sequence: data.frag?.sn,
                start,
                end,
                level: data.frag?.level,
              });
            }
          });
        }
      };

      for (const step of steps) {
        const transitionStartedAt = performance.now();
        const transition = {
          name: step.name,
          action: step.action ?? "reload",
          requestedURL: step.url,
          before: {
            currentTime: video.currentTime,
            readyState: video.readyState,
            buffered: ranges(),
            frames: video.getVideoPlaybackQuality?.().totalVideoFrames ?? 0,
            source: sourceState(),
          },
          events: [],
          mediaEvents: [],
          staleGenerationEvents: [],
          requestedAbsoluteTime: step.requestedAbsoluteTime,
          startupWatchdogReached: false,
        };
        transitions.push(transition);
        activeTransition = transition;
        const minimumMainIndex =
          step.action === "level" ? laneSamples.main.length : 0;
        try {
          if (step.action === "pause") {
            video.pause();
            if (step.detach) {
              hls?.destroy();
              hls = undefined;
              currentURL = undefined;
            }
            await new Promise((resolve) => setTimeout(resolve, step.waitMs));
            if (step.detach) {
              transition.status = "passed";
              transition.durationMs = performance.now() - transitionStartedAt;
              transition.after = {
                currentTime: video.currentTime,
                readyState: video.readyState,
                buffered: ranges(),
                frames: video.getVideoPlaybackQuality?.().totalVideoFrames ?? 0,
              };
              continue;
            }
          } else if (step.action === "level") {
            if (!hls) {
              throw new Error("level transition requested without active hls.js");
            }
            const level = step.level === "last" ? hls.levels.length - 1 : step.level;
            hls.currentLevel = level;
          } else {
            hls?.destroy();
            activeInstanceID = ++nextInstanceID;
            laneSamples = { main: [], audio: [] };
            separateAudio = Boolean(step.expectSeparateAudio);
            hls = new globalThis.Hls({
              enableWorker: true,
              lowLatencyMode: false,
              startLevel: Number.isInteger(step.startLevel) ? step.startLevel : -1,
              startPosition: 0,
              maxBufferLength: 8,
              maxMaxBufferLength: 8,
              manifestLoadingTimeOut: 30_000,
              levelLoadingTimeOut: 30_000,
              fragLoadingTimeOut: 60_000,
            });
            attachEvents(hls, transition, activeInstanceID);
            currentURL = step.url;
            hls.attachMedia(video);
            hls.loadSource(currentURL);
          }

          await waitUntilPlayable(
            transition,
            Number.isFinite(step.expectedRelativeTime)
              ? step.expectedRelativeTime
              : undefined,
          );
          transition.sync = await waitUntilAligned(transition, minimumMainIndex);
          if (transition.staleGenerationEvents.length > 0) {
            throw new Error(
              `${transition.name}: received buffered output from a replaced HLS generation`,
            );
          }
          transition.status = "passed";
          transition.durationMs = performance.now() - transitionStartedAt;
          transition.after = {
            currentTime: video.currentTime,
            readyState: video.readyState,
            buffered: ranges(),
            frames: video.getVideoPlaybackQuality?.().totalVideoFrames ?? 0,
            videoWidth: video.videoWidth,
            videoHeight: video.videoHeight,
            activeLevel: hls?.currentLevel,
            source: sourceState(),
            absolutePosition:
              Number.isFinite(step.requestedAbsoluteTime)
                ? step.requestedAbsoluteTime + video.currentTime
                : undefined,
          };
        } catch (error) {
          transition.status = "failed";
          transition.durationMs = performance.now() - transitionStartedAt;
          transition.error = String(error?.message ?? error);
          hls?.destroy();
          return { ok: false, transitions, failed: transition.name };
        }
      }

      hls?.destroy();
      return { ok: true, transitions };
    },
    { steps: scenario.steps, timeoutMs: timeoutMilliseconds },
  );
} finally {
  report.finishedAt = new Date().toISOString();
  fs.mkdirSync(path.dirname(path.resolve(reportPath)), { recursive: true });
  fs.writeFileSync(reportPath, `${JSON.stringify(report, null, 2)}\n`);
  await browser.close();
}

if (!report.result?.ok) {
  console.error(`Transition scenario failed at ${report.result?.failed ?? "unknown"}`);
  process.exit(1);
}
console.log(`PASS: ${report.result.transitions.length} browser transitions completed`);
