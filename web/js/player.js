import { bootApp } from './boot.js';
import { mountAllTagsEditors } from './tags-editor.js';

bootApp();
mountAllTagsEditors();

const data = window.animationData?.body || {};
const frames = Array.isArray(data.frames) ? data.frames : [];
const character = data.character || '';
const frameBase = data.frameBase || './';
const posterFrame = document.getElementById('posterFrame');
const canvas = document.getElementById('animationCanvas');
const stage = canvas?.parentElement;
const frameCounter = document.getElementById('frameCounter');
const frameDelay = document.getElementById('frameDelay');
const playPauseButton = document.getElementById('playPauseButton');
const progress = document.getElementById('progress');
const playerBackButton = document.getElementById('playerBackButton');

if (posterFrame && !(posterFrame.getAttribute('src') || '').trim()) {
  posterFrame.remove();
}

const ctx = canvas?.getContext("2d", { alpha: false }) || null;
const sources = new Array(frames.length);
const sourceReady = new Array(frames.length);

let currentFrame = 0;
let isPlaying = false;
let isBuffering = false;
let rafId = 0;
let nextFrameAt = 0;
let remainingDelay = frames[0]?.delay ?? 45;
let loadedCount = 0;
let canPlay = false;
let bufferTarget = 0;

// PC：首帧即可播；手机：先攒一段超前缓冲，播放中继续预取
const isMobilePlayback = window.matchMedia(
  "(max-width: 820px), (pointer: coarse)",
).matches;
const BUFFER_MS = 1200;
const BUFFER_MIN_FRAMES = 25;
const BUFFER_MAX_FRAMES = 50;
const PREFETCH_AHEAD = 16;
const LOAD_CONCURRENCY = isMobilePlayback ? 4 : 6;

function frameUrl(file) {
  return new URL(file, new URL(frameBase, document.baseURI)).href;
}

function frameDelayMs(index) {
  return Math.max(1, Number(frames[index]?.delay) || 45);
}

function updateHud(index) {
  if (isBuffering) return;
  const frame = frames[index];
  if (!frame) return;
  frameCounter.textContent = `帧 ${index + 1} / ${frames.length}`;
  frameDelay.textContent = `${frame.delay} ms / 帧`;
  progress.style.width = `${((index + 1) / frames.length) * 100}%`;
}

function displayPixelSize(naturalW, naturalH) {
  const cssW = stage?.clientWidth || naturalW;
  const cssH = stage?.clientHeight || naturalH;
  const dpr = Math.min(window.devicePixelRatio || 1, 2);
  const fit = Math.min(cssW / naturalW, cssH / naturalH, 1);
  return {
    width: Math.max(1, Math.round(naturalW * fit * dpr)),
    height: Math.max(1, Math.round(naturalH * fit * dpr)),
  };
}

function ensureCanvasSize(width, height) {
  if (!canvas) return;
  if (canvas.width === width && canvas.height === height) return;
  canvas.width = width;
  canvas.height = height;
}

function paint(index) {
  const source = sources[index];
  if (!ctx || !canvas || !source) return false;

  const width = source.naturalWidth || source.width;
  const height = source.naturalHeight || source.height;
  if (!width || !height) return false;

  ensureCanvasSize(width, height);
  ctx.drawImage(source, 0, 0, width, height);
  updateHud(index);
  return true;
}

function revealCanvas() {
  if (!canvas) return;
  canvas.hidden = false;
  if (posterFrame) {
    posterFrame.hidden = true;
    posterFrame.classList.remove("active");
  }
}

function loadHtmlImage(url) {
  return new Promise((resolve) => {
    const img = new Image();
    img.decoding = "async";
    img.onload = () => {
      const decode = typeof img.decode === "function" ? img.decode() : Promise.resolve();
      decode.then(
        () => resolve(img),
        () => resolve(img.naturalWidth ? img : null),
      );
    };
    img.onerror = () => resolve(null);
    img.src = url;
  });
}

async function decodeSource(index) {
  const img = await loadHtmlImage(frameUrl(frames[index].file));
  if (!img) return null;

  const target = displayPixelSize(img.naturalWidth, img.naturalHeight);
  const canBitmap = typeof createImageBitmap === "function";
  const needsResize =
    target.width !== img.naturalWidth || target.height !== img.naturalHeight;

  if (canBitmap && needsResize) {
    try {
      return await createImageBitmap(img, {
        resizeWidth: target.width,
        resizeHeight: target.height,
        resizeQuality: "medium",
      });
    } catch {
      return img;
    }
  }

  if (canBitmap) {
    try {
      return await createImageBitmap(img);
    } catch {
      return img;
    }
  }

  return img;
}

function countReadyFrom(start, count) {
  let ready = 0;
  for (let i = 0; i < count; i += 1) {
    if (!sources[(start + i) % frames.length]) break;
    ready += 1;
  }
  return ready;
}

function updateBufferProgress(start = 0) {
  if (!isMobilePlayback || canPlay) return;
  const ready = countReadyFrom(start, bufferTarget);
  const pct = bufferTarget > 0 ? (ready / bufferTarget) * 100 : 0;
  frameCounter.textContent = `缓冲中 ${ready} / ${bufferTarget}`;
  progress.style.width = `${pct}%`;
  if (playPauseButton.disabled) {
    playPauseButton.textContent = "缓冲中";
  }
}

function loadFrame(index) {
  if (sourceReady[index]) return sourceReady[index];

  sourceReady[index] = decodeSource(index).then((source) => {
    if (!source) return false;
    sources[index] = source;
    loadedCount += 1;
    updateBufferProgress(0);
    return true;
  });

  return sourceReady[index];
}

function isFrameReady(index) {
  return Boolean(sources[index]);
}

/** 从 start 起攒够约 BUFFER_MS 的可播帧，并夹在 MIN/MAX 之间 */
function computeBufferSize(start = 0) {
  if (frames.length === 0) return 0;
  let ms = 0;
  let count = 0;
  while (count < frames.length && count < BUFFER_MAX_FRAMES) {
    ms += frameDelayMs((start + count) % frames.length);
    count += 1;
    if (ms >= BUFFER_MS && count >= BUFFER_MIN_FRAMES) break;
  }
  return Math.max(1, count);
}

function prefetchAhead(fromIndex) {
  const ahead = Math.min(PREFETCH_AHEAD, frames.length);
  for (let i = 1; i <= ahead; i += 1) {
    void loadFrame((fromIndex + i) % frames.length);
  }
}

async function loadRange(start, count) {
  if (count <= 0) return true;
  const indexes = Array.from(
    { length: count },
    (_, i) => (start + i) % frames.length,
  );
  let cursor = 0;
  let failed = 0;
  const workers = Array.from(
    { length: Math.min(LOAD_CONCURRENCY, indexes.length) },
    async () => {
      while (cursor < indexes.length) {
        const index = indexes[cursor];
        cursor += 1;
        if (!(await loadFrame(index))) {
          failed += 1;
          console.error(`无法加载动画帧 ${frames[index].file}`);
        }
      }
    },
  );
  await Promise.all(workers);
  return failed === 0;
}

function startBackgroundPreload(startIndex = 0) {
  let cursor = startIndex;
  const workers = Array.from(
    { length: Math.min(LOAD_CONCURRENCY, frames.length) },
    async () => {
      while (cursor < frames.length) {
        const index = cursor;
        cursor += 1;
        if (!(await loadFrame(index))) {
          console.error(`无法加载动画帧 ${frames[index].file}`);
        }
      }
    },
  );
  void Promise.all(workers);
}

async function preloadFrames() {
  if (frames.length === 0) return false;

  loadedCount = 0;
  canPlay = false;

  const firstOk = await loadFrame(0);
  if (!firstOk) return false;
  paint(0);
  revealCanvas();

  if (!isMobilePlayback) {
    if (frames.length > 1) {
      const secondOk = await loadFrame(1);
      if (!secondOk) return false;
    }
    canPlay = true;
    startBackgroundPreload(2);
    return true;
  }

  bufferTarget = computeBufferSize(0);
  updateBufferProgress(0);

  const buffered = await loadRange(0, bufferTarget);
  if (!buffered || countReadyFrom(0, bufferTarget) < bufferTarget) {
    return false;
  }

  canPlay = true;
  startBackgroundPreload(bufferTarget);
  prefetchAhead(0);
  return true;
}

function setBuffering(active) {
  if (isBuffering === active) return;
  isBuffering = active;
  if (active) {
    frameCounter.textContent = "缓冲中…";
    if (isPlaying) playPauseButton.textContent = "缓冲中";
    return;
  }
  if (isPlaying) playPauseButton.textContent = "暂停";
  updateHud(currentFrame);
}

function tick(now) {
  if (!isPlaying) return;

  prefetchAhead(currentFrame);

  if (now >= nextFrameAt) {
    const next = (currentFrame + 1) % frames.length;

    if (!isFrameReady(next)) {
      void loadFrame(next);
      setBuffering(true);
      rafId = window.requestAnimationFrame(tick);
      return;
    }

    if (isBuffering) {
      setBuffering(false);
      currentFrame = next;
      nextFrameAt = now + frameDelayMs(currentFrame);
      paint(currentFrame);
      rafId = window.requestAnimationFrame(tick);
      return;
    }

    let painted = false;
    while (now >= nextFrameAt) {
      const upcoming = (currentFrame + 1) % frames.length;
      if (!isFrameReady(upcoming)) {
        void loadFrame(upcoming);
        setBuffering(true);
        break;
      }

      currentFrame = upcoming;
      nextFrameAt += frameDelayMs(currentFrame);
      painted = true;

      if (now - nextFrameAt > 1000) {
        nextFrameAt = now + frameDelayMs(currentFrame);
        break;
      }
    }

    if (painted) paint(currentFrame);
  }

  rafId = window.requestAnimationFrame(tick);
}

function setPlaying(playing) {
  if (playing && !canPlay) return;
  if (isPlaying === playing) return;
  isPlaying = playing;
  setBuffering(false);
  playPauseButton.textContent = playing ? "暂停" : "播放";
  playPauseButton.setAttribute("aria-pressed", String(playing));

  if (playing) {
    prefetchAhead(currentFrame);
    nextFrameAt = performance.now() + Math.max(0, remainingDelay);
    rafId = window.requestAnimationFrame(tick);
  } else {
    window.cancelAnimationFrame(rafId);
    rafId = 0;
    remainingDelay = Math.max(0, nextFrameAt - performance.now());
  }
}

document.addEventListener("visibilitychange", () => {
  if (document.hidden) setPlaying(false);
});

playPauseButton.addEventListener("click", () => setPlaying(!isPlaying));
playerBackButton.addEventListener("click", () => {
  if (window.history.length > 1) {
    window.history.back();
    return;
  }
  window.location.assign("/");
});

document.addEventListener("keydown", (event) => {
  if (
    event.code !== "Space" ||
    event.repeat ||
    event.target instanceof HTMLButtonElement
  ) {
    return;
  }
  event.preventDefault();
  setPlaying(!isPlaying);
});

if (character) {
  document.getElementById("character").textContent = character;
}

if (frames.length > 0 && canvas && ctx) {
  remainingDelay = frames[currentFrame].delay;
  updateHud(currentFrame);
  playPauseButton.disabled = true;

  preloadFrames()
    .then((ok) => {
      if (!ok) {
        canPlay = false;
        playPauseButton.disabled = true;
        playPauseButton.textContent = "播放";
        frameCounter.textContent = "无法加载动画";
        return;
      }
      paint(currentFrame);
      updateHud(currentFrame);
      playPauseButton.textContent = "播放";
      playPauseButton.disabled = false;
    })
    .catch((error) => {
      console.error("无法初始化动画播放器", error);
      canPlay = false;
      playPauseButton.disabled = true;
      playPauseButton.textContent = "播放";
      frameCounter.textContent = "无法加载动画";
    });
} else {
  playPauseButton.disabled = true;
  frameCounter.textContent = frames.length > 0 ? "无法加载动画" : "没有可播放的帧";
}
