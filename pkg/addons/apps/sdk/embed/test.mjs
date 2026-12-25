import assert from 'node:assert/strict';
import test from 'node:test';
import {
  connectRailgridEmbed,
  EMBED_PROTOCOL,
  MAX_HEIGHT_PX,
  MAX_PROPOSAL_BYTES,
  MAX_PROPS_BYTES,
  MIN_HEIGHT_PX,
} from './index.mjs';

function makeFakeWindow({ embedded = true } = {}) {
  const listeners = new Map();
  const posted = [];
  const parentWin = {
    postMessage(data, targetOrigin) {
      posted.push({ data, targetOrigin });
    },
  };
  const win = {
    parent: null,
    document: { documentElement: { scrollHeight: 420 } },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type).add(fn);
    },
    removeEventListener(type, fn) {
      listeners.get(type)?.delete(fn);
    },
    dispatchMessage({ origin, source, data }) {
      for (const fn of listeners.get('message') ?? []) {
        fn({ origin, source, data });
      }
    },
  };
  win.parent = embedded ? parentWin : win;
  return { win, parentWin, posted };
}

test('embedded handshake locks hostOrigin and rejects spoofed origins', () => {
  const { win, parentWin, posted } = makeFakeWindow({ embedded: true });
  const embed = connectRailgridEmbed({ window: win });

  assert.equal(embed.isEmbedded, true);
  assert.equal(posted.length, 1);
  assert.equal(posted[0].data.type, 'embed:ready');
  assert.equal(posted[0].targetOrigin, '*');

  const themes = [];
  const modes = [];
  const propsSeen = [];
  embed.onThemeChange((t) => themes.push(t));
  embed.onModeChange((m) => modes.push(m));
  embed.onPropsChange((p) => propsSeen.push(p));

  // Initial host message establishes hostOrigin.
  win.dispatchMessage({
    origin: 'https://console.railgrid.example',
    source: parentWin,
    data: {
      protocol: EMBED_PROTOCOL,
      type: 'embed:init',
      payload: {
        surface: 'document',
        mode: 'edit',
        theme: 'dark',
        blockId: 'blk-1',
        widgetId: 'margin-model',
        props: { seats: 500 },
      },
    },
  });

  assert.deepEqual(themes, ['dark']);
  assert.deepEqual(modes, ['edit']);
  assert.deepEqual(propsSeen, [{ seats: 500 }]);

  // Spoofed origin or wrong source must be ignored.
  win.dispatchMessage({
    origin: 'https://evil.example',
    source: parentWin,
    data: { protocol: EMBED_PROTOCOL, type: 'embed:theme', payload: { theme: 'light' } },
  });
  win.dispatchMessage({
    origin: 'https://console.railgrid.example',
    source: {},
    data: { protocol: EMBED_PROTOCOL, type: 'embed:theme', payload: { theme: 'light' } },
  });
  assert.deepEqual(themes, ['dark']);

  // Authentic update from locked hostOrigin applies and outbound posts target hostOrigin.
  win.dispatchMessage({
    origin: 'https://console.railgrid.example',
    source: parentWin,
    data: { protocol: EMBED_PROTOCOL, type: 'embed:theme', payload: { theme: 'light' } },
  });
  assert.deepEqual(themes, ['dark', 'light']);

  embed.reportHeight(40);
  embed.reportHeight(3000);
  assert.equal(posted[1].targetOrigin, 'https://console.railgrid.example');
  assert.equal(posted[1].data.payload.height, MIN_HEIGHT_PX);
  assert.equal(posted[2].data.payload.height, MAX_HEIGHT_PX);

  embed.destroy();
});

test('bounds validation on proposeSummary and updateProps', () => {
  const { win, parentWin, posted } = makeFakeWindow({ embedded: true });
  const embed = connectRailgridEmbed({ window: win });
  win.dispatchMessage({
    origin: 'https://console.railgrid.example',
    source: parentWin,
    data: {
      protocol: EMBED_PROTOCOL,
      type: 'embed:init',
      payload: { surface: 'document', mode: 'edit', theme: 'dark', blockId: 'b1', props: {} },
    },
  });

  assert.throws(() => embed.proposeSummary(''), TypeError);
  assert.throws(() => embed.proposeSummary('a'.repeat(MAX_PROPOSAL_BYTES + 1)), RangeError);
  assert.throws(() => embed.updateProps('not-an-object'), TypeError);
  assert.throws(() => embed.updateProps({ blob: 'x'.repeat(MAX_PROPS_BYTES + 1) }), RangeError);

  assert.equal(embed.proposeSummary('Projected ARR is $4.22M.', 'Summary'), true);
  assert.equal(posted[posted.length - 1].data.type, 'embed:propose-summary');
  embed.destroy();
});

test('standalone mode degrades safely to no-ops', () => {
  const { win, posted } = makeFakeWindow({ embedded: false });
  const embed = connectRailgridEmbed({ window: win });
  assert.equal(embed.isEmbedded, false);
  assert.equal(embed.getState(), null);
  assert.equal(embed.reportHeight(300), false);
  assert.equal(embed.updateProps({ seats: 10 }), false);
  assert.equal(embed.proposeSummary('Note'), false);
  const stop = embed.enableAutoHeight();
  stop();
  assert.equal(posted.length, 0);
  embed.destroy();
});

test('enableAutoHeight registered before embed:init flushes initial measurement on init', () => {
  const { win, parentWin, posted } = makeFakeWindow({ embedded: true });
  const fakeEl = { scrollHeight: 410 };
  class FakeObserver {
    observe() {}
    disconnect() {}
  }
  const embed = connectRailgridEmbed({ window: win, ResizeObserver: FakeObserver });
  const stop = embed.enableAutoHeight(fakeEl);
  assert.equal(posted.length, 1); // only embed:ready so far

  win.dispatchMessage({
    origin: 'https://console.railgrid.example',
    source: parentWin,
    data: {
      protocol: EMBED_PROTOCOL,
      type: 'embed:init',
      payload: { surface: 'document', mode: 'view', theme: 'light', blockId: 'b1', props: {} },
    },
  });

  const resizes = posted.filter((p) => p.data.type === 'embed:resize');
  assert.equal(resizes.length, 1);
  assert.equal(resizes[0].data.payload.height, 410);

  const circular = {};
  circular.self = circular;
  assert.throws(() => embed.updateProps(circular), TypeError);

  stop();
  embed.destroy();
});
