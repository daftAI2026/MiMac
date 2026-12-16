import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import test from 'node:test';
import { attachDiagramCanvas } from './diagram-canvas.js';

test('architecture viewport keeps its clamped height while the SVG zooms', async () => {
  const css = await readFile(new URL('./style.css', import.meta.url), 'utf8');
  const rule = css.match(/\.diagram-viewport\s*\{([^}]*)\}/)?.[1];
  assert.ok(rule, 'diagram viewport rule is present');
  const heightRule = rule.match(/(?:^|;)\s*height:\s*clamp\((\d+)px,\s*(\d+)vh,\s*(\d+)px\)\s*(?:;|$)/);
  assert.ok(heightRule, 'viewport height responds to the window');
  assert.doesNotMatch(rule, /(?:min|max)-height\s*:/);

  const [minimum, viewportPercent, maximum] = heightRule.slice(1).map(Number);
  const computedHeight = windowHeight => Math.min(maximum, Math.max(minimum, windowHeight * viewportPercent / 100));
  for (const [windowHeight, want] of [[400, 330], [800, 520], [1400, 650]]) {
    assert.equal(computedHeight(windowHeight), want, `window height ${windowHeight}`);
  }

  const previousGetComputedStyle = globalThis.getComputedStyle;
  globalThis.getComputedStyle = () => ({
    borderLeftWidth: '1px', borderTopWidth: '1px', paddingLeft: '16px', paddingRight: '16px',
    paddingTop: '16px', paddingBottom: '16px', lineHeight: 'normal', fontSize: '16px',
  });
  try {
    for (const windowHeight of [400, 800, 1400]) {
      const viewportHeight = computedHeight(windowHeight);
      const viewportStyle = { height: '' };
      const listeners = new Map();
      const viewport = {
        style: viewportStyle, scrollLeft: 0, scrollTop: 0, clientWidth: 600,
        clientHeight: viewportHeight, clientLeft: 0, clientTop: 0,
        classList: { contains: () => false, toggle() {} },
        addEventListener: (name, handler) => listeners.set(name, handler),
        removeEventListener: name => listeners.delete(name),
        getBoundingClientRect: () => ({ left: 0, top: 0 }),
        focus() {}, setPointerCapture() {}, hasPointerCapture: () => false, releasePointerCapture() {},
      };
      const svg = { style: {} };
      const canvas = attachDiagramCanvas(viewport, svg, { width: 1000, height: 500 });
      canvas.zoomIn();
      assert.equal(svg.style.width, '1200px');
      assert.equal(viewportStyle.height, '', 'zoom must leave the CSS-owned viewport size untouched');
      canvas.fit();
      assert.equal(viewportStyle.height, '');
      canvas.reset();
      assert.equal(svg.style.width, '1000px');
      assert.equal(viewportStyle.height, '');
      canvas.destroy();
      assert.equal(listeners.size, 0);
    }
  } finally {
    if (previousGetComputedStyle === undefined) delete globalThis.getComputedStyle;
    else globalThis.getComputedStyle = previousGetComputedStyle;
  }
});
