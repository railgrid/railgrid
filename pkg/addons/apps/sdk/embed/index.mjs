/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

export const EMBED_PROTOCOL = 'railgrid.embed.v1';
export const MIN_HEIGHT_PX = 120;
export const MAX_HEIGHT_PX = 1400;
export const MAX_PROPS_BYTES = 8 * 1024;
export const MAX_PROPOSAL_BYTES = 16 * 1024;

const textEncoder = new TextEncoder();

export function clampHeight(height) {
  if (typeof height !== 'number' || !Number.isFinite(height)) {
    return MIN_HEIGHT_PX;
  }
  return Math.max(MIN_HEIGHT_PX, Math.min(MAX_HEIGHT_PX, Math.round(height)));
}

function isPlainObject(value) {
  return !!value && typeof value === 'object' && !Array.isArray(value);
}

function utf8ByteLength(str) {
  return textEncoder.encode(str).byteLength;
}

/**
 * Connect an embedded Railgrid Project route to its host Work Suite surface.
 * Safely degrades to standalone no-ops when opened directly outside an iframe.
 */
export function connectRailgridEmbed(options = {}) {
  const win = options.window ?? (typeof window !== 'undefined' ? window : null);
  const ResizeObserverImpl = options.ResizeObserver ?? (typeof ResizeObserver !== 'undefined' ? ResizeObserver : null);
  const capabilities = Array.isArray(options.capabilities) && options.capabilities.length > 0
    ? [...options.capabilities]
    : ['autoHeight', 'propsUpdate', 'proposals'];

  const isEmbedded = Boolean(win && win.parent && win.parent !== win);

  let hostOrigin = null;
  let state = null;
  let destroyed = false;
  let activeObserver = null;
  let activeMeasure = null;

  const initListeners = new Set();
  const themeListeners = new Set();
  const modeListeners = new Set();
  const propsListeners = new Set();

  function postToHost(type, payload, originOverride) {
    if (!isEmbedded || destroyed) return false;
    const targetOrigin = originOverride ?? hostOrigin;
    if (!targetOrigin) return false;
    win.parent.postMessage({ protocol: EMBED_PROTOCOL, type, payload }, targetOrigin);
    return true;
  }

  function handleMessage(event) {
    if (destroyed || !isEmbedded) return;
    if (event.source !== win.parent) return;
    const msg = event.data;
    if (!isPlainObject(msg) || msg.protocol !== EMBED_PROTOCOL || typeof msg.type !== 'string') {
      return;
    }

    if (msg.type === 'embed:init') {
      if (hostOrigin !== null && event.origin !== hostOrigin) return;
      if (typeof event.origin !== 'string' || !event.origin || event.origin === 'null') return;
      if (!isPlainObject(msg.payload)) return;

      hostOrigin = event.origin;
      const p = msg.payload;
      state = {
        surface: p.surface === 'slides' ? 'slides' : 'document',
        mode: p.mode === 'edit' ? 'edit' : 'view',
        theme: p.theme === 'light' ? 'light' : 'dark',
        blockId: typeof p.blockId === 'string' ? p.blockId : '',
        widgetId: typeof p.widgetId === 'string' ? p.widgetId : undefined,
        props: isPlainObject(p.props) ? { ...p.props } : {},
      };
      for (const cb of initListeners) cb(state);
      for (const cb of themeListeners) cb(state.theme);
      for (const cb of modeListeners) cb(state.mode);
      for (const cb of propsListeners) cb(state.props);
      if (activeMeasure) activeMeasure();
      return;
    }

    // All subsequent host messages must match the origin locked during embed:init.
    if (!hostOrigin || event.origin !== hostOrigin || !state) return;

    if (msg.type === 'embed:theme' && isPlainObject(msg.payload)) {
      const theme = msg.payload.theme === 'light' ? 'light' : 'dark';
      state = { ...state, theme };
      for (const cb of themeListeners) cb(theme);
    } else if (msg.type === 'embed:mode' && isPlainObject(msg.payload)) {
      const mode = msg.payload.mode === 'edit' ? 'edit' : 'view';
      state = { ...state, mode };
      for (const cb of modeListeners) cb(mode);
    } else if (msg.type === 'embed:props' && isPlainObject(msg.payload) && isPlainObject(msg.payload.props)) {
      const props = { ...msg.payload.props };
      state = { ...state, props };
      for (const cb of propsListeners) cb(props);
    }
  }

  if (isEmbedded && typeof win.addEventListener === 'function') {
    win.addEventListener('message', handleMessage);
    postToHost('embed:ready', { capabilities }, options.targetOrigin ?? '*');
  }

  function reportHeight(heightPx) {
    if (!isEmbedded || destroyed || !hostOrigin) return false;
    return postToHost('embed:resize', { height: clampHeight(heightPx) });
  }

  function enableAutoHeight(element) {
    if (!isEmbedded || destroyed || !ResizeObserverImpl) {
      return () => {};
    }
    const target = element ?? win.document?.documentElement;
    if (!target) return () => {};

    if (activeObserver) {
      activeObserver.disconnect();
      activeObserver = null;
      activeMeasure = null;
    }

    const measure = () => {
      const h = target.scrollHeight || target.getBoundingClientRect?.().height || MIN_HEIGHT_PX;
      reportHeight(h);
    };

    const observer = new ResizeObserverImpl(() => {
      measure();
    });
    observer.observe(target);
    activeObserver = observer;
    activeMeasure = measure;
    if (state) measure();

    return () => {
      observer.disconnect();
      if (activeObserver === observer) {
        activeObserver = null;
        activeMeasure = null;
      }
    };
  }

  function updateProps(props) {
    if (!isPlainObject(props)) {
      throw new TypeError('updateProps expects a plain JSON object');
    }
    let serialized;
    try {
      serialized = JSON.stringify(props);
    } catch {
      throw new TypeError('updateProps props must be JSON-serializable');
    }
    if (typeof serialized !== 'string') {
      throw new TypeError('updateProps props must be JSON-serializable');
    }
    if (utf8ByteLength(serialized) > MAX_PROPS_BYTES) {
      throw new RangeError(`props payload exceeds ${MAX_PROPS_BYTES} bytes`);
    }
    if (!isEmbedded || destroyed || !hostOrigin) return false;
    return postToHost('embed:props-update', { props });
  }

  function proposeSummary(markdown, title) {
    if (typeof markdown !== 'string' || markdown.trim() === '') {
      throw new TypeError('proposeSummary expects a non-empty markdown string');
    }
    if (utf8ByteLength(markdown) > MAX_PROPOSAL_BYTES) {
      throw new RangeError(`summary proposal exceeds ${MAX_PROPOSAL_BYTES} bytes`);
    }
    if (title !== undefined && typeof title !== 'string') {
      throw new TypeError('proposeSummary title must be a string when provided');
    }
    if (!isEmbedded || destroyed || !hostOrigin) return false;
    return postToHost('embed:propose-summary', {
      markdown,
      ...(title ? { title: title.trim().slice(0, 120) } : {}),
    });
  }

  return {
    isEmbedded,
    getState: () => state,
    onInit(cb) {
      initListeners.add(cb);
      if (state) cb(state);
      return () => initListeners.delete(cb);
    },
    onThemeChange(cb) {
      themeListeners.add(cb);
      if (state) cb(state.theme);
      return () => themeListeners.delete(cb);
    },
    onModeChange(cb) {
      modeListeners.add(cb);
      if (state) cb(state.mode);
      return () => modeListeners.delete(cb);
    },
    onPropsChange(cb) {
      propsListeners.add(cb);
      if (state) cb(state.props);
      return () => propsListeners.delete(cb);
    },
    reportHeight,
    enableAutoHeight,
    updateProps,
    proposeSummary,
    destroy() {
      destroyed = true;
      if (activeObserver) {
        activeObserver.disconnect();
        activeObserver = null;
      }
      activeMeasure = null;
      if (isEmbedded && typeof win.removeEventListener === 'function') {
        win.removeEventListener('message', handleMessage);
      }
      initListeners.clear();
      themeListeners.clear();
      modeListeners.clear();
      propsListeners.clear();
    },
  };
}
