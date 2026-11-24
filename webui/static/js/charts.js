// Lightweight SVG time-series charts (no dependencies, CSP-safe).
const SVG = 'http://www.w3.org/2000/svg';
let chartSeq = 0;

function svg(tag, attrs = {}) {
  const el = document.createElementNS(SVG, tag);
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, String(v));
  return el;
}

export function niceMax(value) {
  if (!Number.isFinite(value) || value <= 0) return 1;
  const exp = Math.floor(Math.log10(value));
  const base = 10 ** exp;
  for (const m of [1, 1.2, 1.5, 2, 2.5, 3, 4, 5, 6, 8, 10]) if (value <= m * base) return m * base;
  return 10 * base;
}

// buildPath converts points to an SVG path, breaking the line at gaps/nulls.
export function buildPath(points, x, y) {
  let d = '';
  let pen = false;
  for (const p of points) {
    if (p.v === null || p.v === undefined || !Number.isFinite(p.v)) {
      pen = false;
      continue;
    }
    d += (pen ? 'L' : 'M') + x(p.t).toFixed(1) + ' ' + y(p.v).toFixed(1);
    pen = true;
  }
  return d;
}

function segments(points) {
  const out = [];
  let cur = [];
  for (const p of points) {
    if (p.v === null || p.v === undefined || !Number.isFinite(p.v)) {
      if (cur.length) out.push(cur);
      cur = [];
    } else cur.push(p);
  }
  if (cur.length) out.push(cur);
  return out;
}

export class LineChart {
  constructor({title, series, format = v => String(v), height = 190, windowMs = 5 * 60 * 1000, yMax = 0, area = true, subtitle}) {
    this.id = 'c' + ++chartSeq;
    this.series = series;
    this.format = format;
    this.height = height;
    this.windowMs = windowMs;
    this.yMax = yMax;
    this.area = area;
    this.points = [];
    this.legendValues = [];
    this.el = document.createElement('figure');
    this.el.className = 'chart';
    const head = document.createElement('figcaption');
    head.className = 'chart-head';
    const titleEl = document.createElement('div');
    titleEl.className = 'chart-title';
    titleEl.textContent = title || '';
    if (subtitle) {
      const sub = document.createElement('small');
      sub.textContent = subtitle;
      titleEl.appendChild(sub);
    }
    this.legend = document.createElement('div');
    this.legend.className = 'chart-legend';
    series.forEach((s, i) => {
      const item = document.createElement('span');
      item.className = 'legend-item';
      const sw = document.createElement('span');
      sw.className = 'legend-swatch s' + (s.color ?? i);
      const label = document.createElement('span');
      label.className = 'legend-label';
      label.textContent = s.label;
      const value = document.createElement('strong');
      value.className = 'legend-value';
      value.textContent = '—';
      item.append(sw, label, value);
      this.legend.appendChild(item);
      this.legendValues.push(value);
    });
    head.append(titleEl, this.legend);
    this.plot = document.createElement('div');
    this.plot.className = 'chart-plot';
    this.plot.style.height = height + 'px';
    this.tooltip = document.createElement('div');
    this.tooltip.className = 'chart-tip';
    this.tooltip.hidden = true;
    this.plot.appendChild(this.tooltip);
    this.el.append(head, this.plot);
    this.plot.addEventListener('mousemove', ev => this.hover(ev));
    this.plot.addEventListener('mouseleave', () => this.unhover());
    this.ro = new ResizeObserver(() => this.render());
    this.ro.observe(this.plot);
  }

  setWindow(ms) {
    this.windowMs = ms;
    this.render();
  }

  update(points) {
    this.points = points || [];
    this.render();
  }

  values(s, p) {
    if (p.gap) return null;
    const v = s.get ? s.get(p) : p[s.key];
    return v === null || v === undefined || !Number.isFinite(v) ? null : v;
  }

  render() {
    const width = this.plot.clientWidth;
    if (!width) return;
    const height = this.height;
    const pad = {l: 8, r: 64, t: 10, b: 22};
    const end = this.points.length ? this.points[this.points.length - 1].t : Date.now();
    const start = end - this.windowMs;
    const visible = this.points.filter(p => p.t >= start - 10000);
    let max = this.yMax || 0;
    for (const s of this.series) for (const p of visible) {
      const v = this.values(s, p);
      if (v !== null && v > max) max = v;
    }
    max = this.yMax && this.yMax >= max ? this.yMax : niceMax(max * 1.1);
    const iw = width - pad.l - pad.r;
    const ih = height - pad.t - pad.b;
    const x = t => pad.l + ((t - start) / this.windowMs) * iw;
    const y = v => pad.t + ih - (Math.min(v, max) / max) * ih;
    this.geom = {x, y, start, end, pad, iw, ih, max, visible};
    const root = svg('svg', {class: 'chart-svg', width, height, viewBox: '0 0 ' + width + ' ' + height, role: 'img'});
    const defs = svg('defs');
    root.appendChild(defs);
    for (let i = 0; i <= 4; i++) {
      const gy = pad.t + (ih * i) / 4;
      root.appendChild(svg('line', {class: 'chart-grid', x1: pad.l, x2: pad.l + iw, y1: gy, y2: gy}));
      const label = svg('text', {class: 'chart-axis', x: pad.l + iw + 8, y: gy + 4});
      label.textContent = this.format(max * (1 - i / 4));
      root.appendChild(label);
    }
    const tl = svg('text', {class: 'chart-axis', x: pad.l, y: height - 6});
    tl.textContent = '-' + Math.round(this.windowMs / 60000) + ' min';
    const tr = svg('text', {class: 'chart-axis', x: pad.l + iw, y: height - 6, 'text-anchor': 'end'});
    tr.textContent = 'now';
    root.append(tl, tr);
    this.series.forEach((s, i) => {
      const c = s.color ?? i;
      const pts = visible.map(p => ({t: p.t, v: this.values(s, p)}));
      if (this.area) {
        const gid = this.id + 'g' + i;
        const grad = svg('linearGradient', {id: gid, x1: 0, y1: 0, x2: 0, y2: 1, class: 'grad s' + c});
        grad.append(svg('stop', {offset: '0%', class: 'stop-top'}), svg('stop', {offset: '100%', class: 'stop-bottom'}));
        defs.appendChild(grad);
        for (const seg of segments(pts)) {
          if (seg.length < 2) continue;
          const d = buildPath(seg, x, y) + 'L' + x(seg[seg.length - 1].t).toFixed(1) + ' ' + (pad.t + ih) + 'L' + x(seg[0].t).toFixed(1) + ' ' + (pad.t + ih) + 'Z';
          root.appendChild(svg('path', {d, class: 'chart-area', fill: 'url(#' + gid + ')'}));
        }
      }
      const d = buildPath(pts, x, y);
      if (d) root.appendChild(svg('path', {d, class: 'chart-line s' + c}));
      let latest = null;
      for (let j = pts.length - 1; j >= 0; j--) if (pts[j].v !== null) {
        latest = pts[j].v;
        break;
      }
      this.legendValues[i].textContent = latest === null ? '—' : this.format(latest);
    });
    if (!visible.some(p => !p.gap)) {
      const t = svg('text', {class: 'chart-empty', x: pad.l + iw / 2, y: pad.t + ih / 2, 'text-anchor': 'middle'});
      t.textContent = 'Collecting samples…';
      root.appendChild(t);
    }
    this.cursor = svg('line', {class: 'chart-cursor', x1: 0, x2: 0, y1: pad.t, y2: pad.t + ih, visibility: 'hidden'});
    root.appendChild(this.cursor);
    this.dots = this.series.map((s, i) => {
      const dot = svg('circle', {class: 'chart-dot s' + (s.color ?? i), r: 3.5, cx: 0, cy: 0, visibility: 'hidden'});
      root.appendChild(dot);
      return dot;
    });
    if (this.svgEl) this.svgEl.replaceWith(root);
    else this.plot.insertBefore(root, this.tooltip);
    this.svgEl = root;
    if (this.hoverX !== undefined) this.showAt(this.hoverX);
  }

  hover(ev) {
    const rect = this.plot.getBoundingClientRect();
    this.hoverX = ev.clientX - rect.left;
    this.showAt(this.hoverX);
  }

  showAt(px) {
    const g = this.geom;
    if (!g || !g.visible.length) return;
    const t = g.start + ((px - g.pad.l) / g.iw) * (g.end - g.start);
    let best = null;
    for (const p of g.visible) if (!p.gap && (!best || Math.abs(p.t - t) < Math.abs(best.t - t))) best = p;
    if (!best) return;
    const cx = g.x(best.t);
    this.cursor.setAttribute('x1', cx);
    this.cursor.setAttribute('x2', cx);
    this.cursor.setAttribute('visibility', 'visible');
    this.tooltip.replaceChildren();
    const time = document.createElement('div');
    time.className = 'chart-tip-time';
    time.textContent = new Date(best.t).toLocaleTimeString();
    this.tooltip.appendChild(time);
    this.series.forEach((s, i) => {
      const v = this.values(s, best);
      const dot = this.dots[i];
      if (v === null) dot.setAttribute('visibility', 'hidden');
      else {
        dot.setAttribute('cx', cx);
        dot.setAttribute('cy', g.y(v));
        dot.setAttribute('visibility', 'visible');
      }
      const row = document.createElement('div');
      row.className = 'chart-tip-row';
      const sw = document.createElement('span');
      sw.className = 'legend-swatch s' + (s.color ?? i);
      const label = document.createElement('span');
      label.textContent = s.label;
      const val = document.createElement('strong');
      val.textContent = v === null ? '—' : this.format(v);
      row.append(sw, label, val);
      this.tooltip.appendChild(row);
    });
    this.tooltip.hidden = false;
    const tipW = this.tooltip.offsetWidth;
    const left = cx + 12 + tipW > this.plot.clientWidth ? cx - tipW - 12 : cx + 12;
    this.tooltip.style.left = Math.max(0, left) + 'px';
  }

  unhover() {
    this.hoverX = undefined;
    this.tooltip.hidden = true;
    if (this.cursor) this.cursor.setAttribute('visibility', 'hidden');
    for (const d of this.dots || []) d.setAttribute('visibility', 'hidden');
  }

  dispose() {
    this.ro.disconnect();
  }
}

// sparkline renders a tiny trend line for cards and tables.
export function sparkline(points, get, {width = 120, height = 32, color = 0, max = 0} = {}) {
  const root = svg('svg', {class: 'spark', width, height, viewBox: '0 0 ' + width + ' ' + height, 'aria-hidden': 'true'});
  const pts = (points || []).slice(-60).map(p => ({t: p.t, v: p.gap ? null : get(p)}));
  const vals = pts.map(p => p.v).filter(v => v !== null && Number.isFinite(v));
  if (vals.length < 2) {
    root.appendChild(svg('line', {class: 'spark-base', x1: 0, x2: width, y1: height - 1, y2: height - 1}));
    return root;
  }
  const top = max || niceMax(Math.max(...vals) * 1.1);
  const t0 = pts[0].t, t1 = pts[pts.length - 1].t || t0 + 1;
  const x = t => ((t - t0) / Math.max(1, t1 - t0)) * width;
  const y = v => height - 2 - (Math.min(v, top) / top) * (height - 4);
  const d = buildPath(pts, x, y);
  const firstSeg = segments(pts);
  for (const seg of firstSeg) {
    if (seg.length < 2) continue;
    const area = buildPath(seg, x, y) + 'L' + x(seg[seg.length - 1].t).toFixed(1) + ' ' + height + 'L' + x(seg[0].t).toFixed(1) + ' ' + height + 'Z';
    root.appendChild(svg('path', {d: area, class: 'spark-area s' + color}));
  }
  root.appendChild(svg('path', {d, class: 'spark-line s' + color}));
  return root;
}

// meter renders a horizontal usage bar (0..1).
export function meter(fraction, cls = '', thresholds = true) {
  const outer = document.createElement('div');
  outer.className = 'meter' + (cls ? ' ' + cls : '');
  const inner = document.createElement('div');
  inner.className = 'meter-fill';
  const f = Math.max(0, Math.min(1, Number(fraction) || 0));
  inner.style.width = (f * 100).toFixed(1) + '%';
  if (thresholds && f > 0.9) outer.classList.add('meter-hot');
  else if (thresholds && f > 0.7) outer.classList.add('meter-warm');
  outer.appendChild(inner);
  return outer;
}
