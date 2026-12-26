#!/usr/bin/env node
// Drives Plarr's real player in Chromium over short synthetic media and checks
// that the picture, the sound and the subtitles all match the timeline.
//
// Every fixture draws its frame number as eight vertical bars, plays a tone at
// each whole second and carries one subtitle cue per second. That makes the
// position actually shown measurable, independently of what the player claims.

import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import process from "node:process";
import { parseArgs } from "node:util";
import { chromium } from "../web/node_modules/playwright-core/index.mjs";

const { values: options } = parseArgs({
  options: {
    base: { type: "string" },
    fixtures: { type: "string" },
    "ffmpeg-container": { type: "string" },
    prefix: { type: "string", default: "" },
    chrome: { type: "string" },
    report: { type: "string" },
    case: { type: "string", multiple: true, default: [] },
    mode: { type: "string", multiple: true, default: [] },
    "generate-only": { type: "boolean", default: false },
    "timeout-ms": { type: "string", default: "20000" },
  },
});
if (!options.fixtures || (!options["generate-only"] && !options.base)) {
  console.error(
    "Usage: node scripts/verify_player.mjs --base <origin> --fixtures <host directory mounted as media> " +
      "[--ffmpeg-container <name>] [--prefix <directory below the media root>] [--chrome <path>] " +
      "[--case <name>]... [--mode auto|original]... [--generate-only] [--report <json>]",
  );
  process.exit(2);
}

const DURATION = 10;
const KEYFRAMES = "0,2.6,5.3";
const x264 = ["-c:v", "libx264", "-preset", "ultrafast", "-g", "1000", "-sc_threshold", "0", "-force_key_frames", KEYFRAMES];
const x265 = (transfer) => [
  "-c:v", "libx265", "-preset", "ultrafast", "-pix_fmt", "yuv420p10le",
  "-force_key_frames", KEYFRAMES,
  "-x265-params", `log-level=error:keyint=1000:scenecut=0:colorprim=bt2020:transfer=${transfer}:colormatrix=bt2020nc`,
  "-color_primaries", "bt2020", "-color_trc", transfer, "-colorspace", "bt2020nc",
];
const hdrFilter = (transfer) =>
  `,format=yuv420p10le,setparams=color_primaries=bt2020:color_trc=${transfer}:colorspace=bt2020nc`;

// Each case names one property of real libraries that has its own code path.
const CASES = {
  "h264-aac": { ext: "mkv", video: x264, audio: ["-c:a", "aac"] },
  "h264-aac-mp4": { ext: "mp4", video: x264, audio: ["-c:a", "aac"], subtitles: false },
  // The second track plays its tone half a second later than the first.
  "h264-two-audios": { ext: "mkv", video: x264, audio: ["-c:a", "ac3"], alternateTone: 0.5 },
  "h264-ac3-5.1": { ext: "mkv", video: x264, audio: ["-c:a", "ac3", "-ac", "6"] },
  "h264-eac3-side": { ext: "mkv", video: x264, audio: ["-af", "aformat=channel_layouts=5.1(side)", "-c:a", "eac3"] },
  "h264-flac-7.1": { ext: "mkv", video: x264, audio: ["-af", "aformat=channel_layouts=7.1", "-c:a", "flac"] },
  "h264-pcm-6.1": { ext: "mkv", video: x264, audio: ["-af", "aformat=channel_layouts=6.1", "-c:a", "pcm_s16le"] },
  "h264-opus": { ext: "mkv", video: x264, audio: ["-c:a", "libopus"] },
  "h264-mp3": { ext: "mkv", video: x264, audio: ["-c:a", "libmp3lame"] },
  "h264-aac-44k-mono": { ext: "mkv", video: x264, audio: ["-c:a", "aac", "-ar", "44100", "-ac", "1"] },
  "h264-silent": { ext: "mkv", video: x264, audio: null },
  "h264-10bit": { ext: "mkv", video: [...x264, "-pix_fmt", "yuv420p10le"], audio: ["-c:a", "aac"] },
  "h264-portrait": { ext: "mkv", size: "360x640", video: x264, audio: ["-c:a", "aac"] },
  "h264-odd-aspect": { ext: "mkv", size: "718x302", video: x264, audio: ["-c:a", "aac"] },
  "h264-cover-art": { ext: "mp4", video: x264, audio: ["-c:a", "aac"], cover: true, subtitles: false },
  "h264-ts": { ext: "ts", video: x264, audio: ["-c:a", "ac3"], subtitles: false },
  "h264-50fps": { ext: "mkv", rate: 25, video: x264, audio: ["-c:a", "aac"] },
  "hevc-sdr": { ext: "mkv", video: ["-c:v", "libx265", "-preset", "ultrafast", "-force_key_frames", KEYFRAMES, "-x265-params", "log-level=error:keyint=1000:scenecut=0"], audio: ["-c:a", "aac"] },
  "hevc-pq": { ext: "mkv", size: "1280x536", filter: hdrFilter("smpte2084"), video: x265("smpte2084"), audio: ["-af", "aformat=channel_layouts=5.1(side)", "-c:a", "eac3"] },
  "hevc-hlg": { ext: "mkv", size: "1280x536", filter: hdrFilter("arib-std-b67"), video: x265("arib-std-b67"), audio: ["-c:a", "aac"] },
  "vp9-opus": { ext: "webm", video: ["-c:v", "libvpx-vp9", "-deadline", "realtime", "-cpu-used", "8", "-g", "1000", "-force_key_frames", KEYFRAMES], audio: ["-c:a", "libopus"], subtitles: false },
  "vp9-ac3": { ext: "mkv", video: ["-c:v", "libvpx-vp9", "-deadline", "realtime", "-cpu-used", "8", "-g", "1000", "-force_key_frames", KEYFRAMES], audio: ["-c:a", "ac3"] },
  "av1-opus": { ext: "mkv", video: ["-c:v", "libsvtav1", "-preset", "10", "-crf", "12", "-g", "60"], audio: ["-c:a", "libopus"] },
  "mpeg2-ac3-interlaced": { ext: "mkv", rate: 25, video: ["-flags", "+ilme+ildct", "-c:v", "mpeg2video", "-b:v", "6M", "-g", "15"], audio: ["-c:a", "ac3"] },
  "mpeg4-mp3-avi": { ext: "avi", video: ["-c:v", "mpeg4", "-q:v", "3", "-g", "120"], audio: ["-c:a", "libmp3lame"], subtitles: false },
};

function ffmpeg(args) {
  const command = ["ffmpeg", "-hide_banner", "-loglevel", "error", "-y", ...args];
  if (options["ffmpeg-container"]) {
    execFileSync("docker", ["exec", options["ffmpeg-container"], ...command], { stdio: "pipe" });
  } else {
    execFileSync(command[0], command.slice(1), { stdio: "pipe" });
  }
}

function fixtureName(name) {
  return `player-${name}.${CASES[name].ext}`;
}

function generate(name) {
  const host = path.join(options.fixtures, fixtureName(name));
  if (fs.existsSync(host)) return;
  const fixture = CASES[name];
  const rate = fixture.rate ?? 24;
  const container = options["ffmpeg-container"];
  const work = container ? "/tmp" : options.fixtures;
  const output = `${work}/partial-${fixtureName(name)}`;
  const [width, height] = (fixture.size ?? "640x360").split("x").map(Number);
  const bars = Array.from(
    { length: 8 },
    (_, bit) =>
      `drawbox=x=${Math.floor((bit * width) / 8)}:y=0:w=${Math.ceil(width / 8)}:h=${height}:color=white:t=fill:enable='mod(floor(n/${2 ** bit}),2)'`,
  ).join(",");
  const inputs = ["-f", "lavfi", "-i", `color=black:s=${width}x${height}:r=${rate}:d=${DURATION},${bars}${fixture.filter ?? ""}`];
  const maps = ["-map", "0:v"];
  let next = 1;
  if (fixture.audio) {
    const tones = [0, ...(fixture.alternateTone ? [fixture.alternateTone] : [])];
    for (const phase of tones) {
      inputs.push("-f", "lavfi", "-i", `aevalsrc=if(lt(mod(t+${1 - phase}\\,1)\\,0.125)\\,0.5*sin(2*PI*1000*t)\\,0):s=48000:d=${DURATION}`);
      maps.push("-map", `${next++}:a`);
    }
  }
  if (fixture.subtitles !== false) {
    const subtitle = path.join(options.fixtures, "player-subtitles.srt");
    if (!fs.existsSync(subtitle)) {
      fs.writeFileSync(
        subtitle,
        Array.from({ length: DURATION }, (_, second) => {
          const stamp = (value, ms) => `00:00:${String(value).padStart(2, "0")},${ms}`;
          return `${second + 1}\n${stamp(second, "000")} --> ${stamp(second, "999")}\ncue ${second}\n`;
        }).join("\n"),
      );
    }
    if (container) execFileSync("docker", ["cp", "-q", subtitle, `${container}:/tmp/player-subtitles.srt`]);
    inputs.push("-i", container ? "/tmp/player-subtitles.srt" : subtitle);
    maps.push("-map", `${next++}:s`, "-c:s", "srt", "-metadata:s:s:0", "language=eng");
  }
  if (fixture.cover) {
    // Some muxers list the attached picture before the programme video.
    inputs.push("-f", "lavfi", "-i", "color=red:s=300x300:d=0.04");
    maps.unshift("-map", `${next++}:v`);
    ffmpeg([...inputs, ...maps, "-c:v:0", "mjpeg", "-disposition:v:0", "attached_pic",
      ...fixture.video.map((argument) => (argument === "-c:v" ? "-c:v:1" : argument)), ...(fixture.audio ?? []), output]);
  } else {
    ffmpeg([...inputs, ...maps, ...fixture.video, ...(fixture.audio ?? []), "-t", String(DURATION), output]);
  }
  if (container) execFileSync("docker", ["cp", "-q", `${container}:${output}`, host]);
  else fs.renameSync(output, host);
}

const names = Object.keys(CASES).filter((name) => !options.case.length || options.case.includes(name));
fs.mkdirSync(options.fixtures, { recursive: true });
for (const name of names) generate(name);
if (options["generate-only"]) process.exit(0);

// Installed before the player so the analyser taps the element it creates.
function instrument() {
  const samples = { audio: [], lastTone: 0 };
  window.__verify = samples;
  const attach = () => {
    const video = document.querySelector("video");
    if (!video) return void setTimeout(attach, 20);
    const context = new AudioContext();
    const analyser = context.createAnalyser();
    analyser.fftSize = 512;
    context.createMediaElementSource(video).connect(analyser);
    analyser.connect(context.destination);
    const data = new Float32Array(analyser.fftSize);
    let loud = false;
    setInterval(() => {
      analyser.getFloatTimeDomainData(data);
      const peak = data.reduce((max, value) => Math.max(max, Math.abs(value)), 0);
      if (peak > 0.05 && !loud) samples.audio.push({ media: video.currentTime });
      loud = peak > 0.05;
    }, 8);
  };
  addEventListener("DOMContentLoaded", attach);
}

function sample(rate) {
  const video = document.querySelector("video");
  const slider = document.querySelector("input.timeline");
  const text = document.body.innerText.replace(/\s+/g, " ");
  if (/playback unavailable/i.test(text)) return { failure: text.slice(0, 160) };
  if (!video || video.readyState < 2 || video.seeking || video.ended) return {};
  const canvas = (window.__verify.canvas ??= Object.assign(document.createElement("canvas"), { width: 320, height: 180 }));
  const context = canvas.getContext("2d", { willReadFrequently: true });
  context.drawImage(video, 0, 0, 320, 180);
  const row = context.getImageData(0, 90, 320, 1).data;
  let frame = 0;
  for (let bit = 0; bit < 8; bit++) if (row[(bit * 40 + 20) * 4] > 110) frame |= 1 << bit;
  const cues = [...video.textTracks].flatMap((track) => [...(track.activeCues ?? [])].map((cue) => cue.text));
  return {
    timeline: Number(slider?.value),
    content: frame / rate,
    media: video.currentTime,
    paused: video.paused,
    cues,
  };
}

async function waitForPlayback(page, target, rate) {
  const deadline = Date.now() + Number(options["timeout-ms"]);
  const startedAt = Date.now();
  let last = {};
  while (Date.now() < deadline) {
    last = await page.evaluate(sample, rate);
    if (last.failure) return { error: last.failure };
    if (last.paused === false && last.timeline >= target - 0.2 && last.timeline < target + 3 && last.media > 0) {
      return { seconds: (Date.now() - startedAt) / 1000 };
    }
    await page.waitForTimeout(50);
  }
  return { error: `did not play at ${target} s: ${JSON.stringify(last)}` };
}

async function verifyPosition(page, target, fixture, hasSubtitles, tonePhase) {
  const rate = fixture.rate ?? 24;
  const started = await waitForPlayback(page, target, rate);
  if (started.error) return started;
  await page.evaluate(() => { window.__verify.audio = []; });
  const skews = [];
  const wrongCues = [];
  let shift = 0;
  // A quality switch may reopen the source meanwhile; measure until there are
  // enough frames instead of for a fixed time.
  const deadline = Date.now() + 6000;
  while (skews.length < 13 && Date.now() < deadline) {
    await page.waitForTimeout(100);
    const state = await page.evaluate(sample, rate);
    if (state.failure) return { error: state.failure };
    if (state.content === undefined || state.paused) continue;
    skews.push(state.timeline - state.content);
    shift = state.content - state.media;
    const phase = state.content % 1;
    if (hasSubtitles && phase > 0.25 && phase < 0.75 && !state.cues.includes(`cue ${Math.floor(state.content)}`)) {
      wrongCues.push(`${state.content.toFixed(2)}→${state.cues.join("+") || "none"}`);
    }
  }
  const skew = skews.sort((left, right) => left - right)[Math.floor(skews.length / 2)];
  const problems = [];
  if (skew === undefined) problems.push("no frames were measured");
  // The timeline is refreshed by timeupdate, up to a quarter of a second late.
  else if (Math.abs(skew) > 0.35) problems.push(`timeline is ${skew.toFixed(2)} s away from the picture`);
  if (wrongCues.length > 1) problems.push(`wrong subtitles: ${wrongCues.slice(0, 3).join(", ")}`);
  let toneOffset;
  if (fixture.audio) {
    const tones = await page.evaluate(() => window.__verify.audio.map((tone) => tone.media));
    if (!tones.length) problems.push("no audible tone");
    else {
      const phases = tones.map((media) => { const phase = (((media + shift - tonePhase) % 1) + 1) % 1; return phase > 0.5 ? phase - 1 : phase; });
      toneOffset = phases.sort((left, right) => Math.abs(left) - Math.abs(right))[0];
      if (Math.abs(toneOffset) > 0.2) problems.push(`sound is ${toneOffset.toFixed(2)} s away from the picture`);
    }
  }
  return { seconds: started.seconds, skew, toneOffset, error: problems.join("; ") || undefined };
}

const browser = await chromium.launch({
  executablePath: options.chrome,
  headless: true,
  args: ["--autoplay-policy=no-user-gesture-required", "--mute-audio"],
});
const modes = options.mode.length ? options.mode : ["auto", "original"];
const results = [];
for (const name of names) {
  const fixture = CASES[name];
  const hasSubtitles = fixture.subtitles !== false;
  for (const mode of modes) {
    const page = await browser.newPage({ viewport: { width: 960, height: 540 } });
    const failures = [];
    page.on("response", (response) => {
      if (response.status() >= 400) failures.push(`${response.status()} ${new URL(response.url()).pathname.replace(/.*\/media\/[^/]+/, "")}`);
    });
    page.on("pageerror", (error) => failures.push(`pageerror ${error.message}`));
    await page.addInitScript(instrument);
    const id = Buffer.from(options.prefix + fixtureName(name)).toString("base64url");
    // Open in the middle, where every window has a non-zero start; go back to
    // the beginning; then seek past a sparse keyframe and back again.
    const [opening, ...seeks] = [7.6, 0, 6.7, 3.4];
    const query = new URLSearchParams({ start: String(opening), subtitlesEnabled: "true", subtitles: "eng" });
    if (mode === "original") query.set("quality", "original");
    await page.goto(`${options.base}/#/play/${id}?${query}`);
    let tonePhase = 0;
    for (const target of [opening, ...seeks]) {
      if (target !== opening) {
        await page.mouse.move(400, 200);
        await page.evaluate((value) => {
          const slider = document.querySelector("input.timeline");
          if (!slider) return;
          // A slow first measurement may have reached the end of the short
          // fixture, and seeking back from there leaves the player paused.
          const video = document.querySelector("video");
          const ended = video.ended;
          slider.value = String(value);
          slider.dispatchEvent(new Event("input", { bubbles: true }));
          slider.dispatchEvent(new Event("change", { bubbles: true }));
          if (ended) void video.play().catch(() => undefined);
        }, target);
      }
      const result = await verifyPosition(page, target, fixture, hasSubtitles, tonePhase);
      results.push({ case: name, mode, target, ...result, http: [...new Set(failures)] });
      const detail = result.error ?? `skew ${result.skew.toFixed(2)} s, sound ${result.toneOffset?.toFixed(2) ?? "-"} s`;
      console.log(`${result.error ? "FAIL" : "ok  "} ${name} ${mode} @${target} ${result.seconds?.toFixed(1) ?? "-"}s ${detail}${result.error && failures.length ? ` [${[...new Set(failures)].slice(0, 4).join(", ")}]` : ""}`);
      if (!result.seconds && result.error) break;
      failures.length = 0;
      // Choose the other track once; every later seek has to keep it.
      if (fixture.alternateTone && !tonePhase) {
        await page.mouse.move(400, 200);
        await page.getByRole("button", { name: "Audio tracks" }).click();
        await page.locator(".popover button").nth(1).click();
        tonePhase = fixture.alternateTone;
      }
    }
    await page.close();
  }
}
await Promise.race([browser.close(), new Promise((resolve) => setTimeout(resolve, 3000))]);
const failed = results.filter((result) => result.error).length;
console.log(`${results.length - failed} passed, ${failed} failed`);
if (options.report) fs.writeFileSync(options.report, `${JSON.stringify(results, null, 2)}\n`);
process.exit(failed ? 1 : 0);
