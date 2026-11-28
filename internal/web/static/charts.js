// Zero-dependency crisp SVG chart renderer for Token Ledger.

const SVG_NS = 'http://www.w3.org/2000/svg';

let tooltipEl = null;

function ensureTooltip() {
  if (!tooltipEl) {
    tooltipEl = document.createElement('div');
    tooltipEl.className = 'chart-tooltip hidden';
    document.body.appendChild(tooltipEl);
  }
  return tooltipEl;
}

function showTooltip(evt, text) {
  const el = ensureTooltip();
  el.textContent = text;
  el.classList.remove('hidden');
  const pad = 12;
  const x = Math.min(window.innerWidth - 260, evt.clientX + pad);
  const y = Math.max(10, evt.clientY - 64);
  el.style.left = `${x}px`;
  el.style.top = `${y}px`;
}

function hideTooltip() {
  if (tooltipEl) tooltipEl.classList.add('hidden');
}

function svgEl(tag, attrs = {}) {
  const el = document.createElementNS(SVG_NS, tag);
  for (const [k, v] of Object.entries(attrs)) {
    el.setAttribute(k, String(v));
  }
  return el;
}

function colorDotSvg(color) {
  const s = svgEl('svg', { viewBox: '0 0 10 10', width: 9, height: 9, class: 'legend-swatch' });
  s.appendChild(svgEl('circle', { cx: 5, cy: 5, r: 4.5, fill: color }));
  return s;
}

function clear(container) {
  while (container.firstChild) container.removeChild(container.firstChild);
}

export function fmtUSD(v) {
  const n = Number(v || 0);
  if (Math.abs(n) >= 100) return `$${n.toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`;
  if (Math.abs(n) >= 1) return `$${n.toFixed(2)}`;
  if (Math.abs(n) === 0) return '$0.00';
  return `$${n.toFixed(4)}`;
}

export function fmtTokens(v) {
  const n = Number(v || 0);
  if (n >= 1_000_000_000) return `${(n / 1_000_000_000).toFixed(2)}B`;
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(2)}M`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}K`;
  return String(Math.round(n));
}

export function renderLegend(container, items, opts = {}) {
  clear(container);
  const interactive = typeof opts.onToggle === 'function';
  const hiddenKeys = opts.hiddenKeys || new Set();

  for (const item of items) {
    const key = item.key || item.label;
    const isHidden = hiddenKeys.has(key);
    const node = document.createElement(interactive ? 'button' : 'span');
    if (interactive) {
      node.type = 'button';
      node.className = `legend-item interactive${isHidden ? ' muted-off' : ''}`;
      node.title = isHidden ? `Show ${item.label}` : `Hide ${item.label}`;
      node.addEventListener('click', () => opts.onToggle(key));
    } else {
      node.className = 'legend-item';
    }
    node.appendChild(colorDotSvg(item.color));
    node.appendChild(document.createTextNode(item.label));
    container.appendChild(node);
  }
}

export function renderCostChart(container, timeseries) {
  clear(container);
  if (!timeseries || timeseries.length === 0) {
    const p = document.createElement('p');
    p.className = 'muted small';
    p.textContent = 'No usage data in this date range.';
    container.appendChild(p);
    return;
  }

  const W = 620, H = 220;
  const padL = 54, padR = 16, padT = 14, padB = 30;
  const plotW = W - padL - padR;
  const plotH = H - padT - padB;

  const maxVal = Math.max(
    0.01,
    ...timeseries.map((d) => Math.max(d.direct_api_usd || 0, d.credit_usd || 0, d.active_usd || 0))
  );

  const svg = svgEl('svg', { viewBox: `0 0 ${W} ${H}`, class: 'chart-svg' });

  const ticks = 4;
  for (let i = 0; i <= ticks; i++) {
    const frac = i / ticks;
    const y = padT + plotH * (1 - frac);
    svg.appendChild(svgEl('line', { x1: padL, y1: y, x2: W - padR, y2: y, stroke: '#222d3f', 'stroke-width': 1 }));
    const lbl = svgEl('text', { x: padL - 8, y: y + 4, fill: '#7f8fa8', 'font-size': 10.5, 'text-anchor': 'end' });
    lbl.textContent = fmtUSD(maxVal * frac);
    svg.appendChild(lbl);
  }

  const xAt = (i) => timeseries.length === 1 ? padL + plotW / 2 : padL + (i / (timeseries.length - 1)) * plotW;
  const yAt = (v) => padT + plotH * (1 - Math.max(0, v) / maxVal);

  const drawSeries = (key, color, fillAlpha) => {
    const pts = timeseries.map((d, i) => [xAt(i), yAt(d[key] || 0)]);
    if (pts.length > 1) {
      const lineD = pts.map(([x, y], i) => `${i === 0 ? 'M' : 'L'}${x.toFixed(1)},${y.toFixed(1)}`).join(' ');
      if (fillAlpha > 0) {
        const areaD = `${lineD} L${pts[pts.length - 1][0].toFixed(1)},${(padT + plotH).toFixed(1)} L${pts[0][0].toFixed(1)},${(padT + plotH).toFixed(1)} Z`;
        svg.appendChild(svgEl('path', { d: areaD, fill: color, 'fill-opacity': fillAlpha }));
      }
      svg.appendChild(svgEl('path', { d: lineD, fill: 'none', stroke: color, 'stroke-width': 2, 'stroke-linejoin': 'round' }));
    } else if (pts.length === 1) {
      svg.appendChild(svgEl('circle', { cx: pts[0][0], cy: pts[0][1], r: 4, fill: color }));
    }
  };

  drawSeries('direct_api_usd', '#3b82f6', 0.16);
  drawSeries('credit_usd', '#10b981', 0.10);

  const step = Math.max(1, Math.ceil(timeseries.length / 6));
  for (let i = 0; i < timeseries.length; i += step) {
    const lbl = svgEl('text', { x: xAt(i), y: H - 8, fill: '#7f8fa8', 'font-size': 10.5, 'text-anchor': 'middle' });
    lbl.textContent = timeseries[i].bucket.slice(5);
    svg.appendChild(lbl);
  }

  const crosshair = svgEl('line', {
    x1: 0, y1: padT, x2: 0, y2: padT + plotH,
    stroke: '#475569', 'stroke-width': 1, 'stroke-dasharray': '3 3', visibility: 'hidden',
  });
  const directDot = svgEl('circle', { r: 4, fill: '#3b82f6', stroke: '#0c1017', 'stroke-width': 1.5, visibility: 'hidden' });
  const creditDot = svgEl('circle', { r: 4, fill: '#10b981', stroke: '#0c1017', 'stroke-width': 1.5, visibility: 'hidden' });
  svg.appendChild(crosshair);
  svg.appendChild(directDot);
  svg.appendChild(creditDot);

  const sliceW = Math.max(8, plotW / Math.max(1, timeseries.length));
  timeseries.forEach((d, i) => {
    const cx = xAt(i);
    const rect = svgEl('rect', {
      x: Math.max(padL, cx - sliceW / 2),
      y: padT,
      width: sliceW,
      height: plotH,
      fill: 'transparent',
    });
    rect.addEventListener('mousemove', (evt) => {
      crosshair.setAttribute('x1', cx);
      crosshair.setAttribute('x2', cx);
      crosshair.setAttribute('visibility', 'visible');
      directDot.setAttribute('cx', cx);
      directDot.setAttribute('cy', yAt(d.direct_api_usd || 0));
      directDot.setAttribute('visibility', 'visible');
      creditDot.setAttribute('cx', cx);
      creditDot.setAttribute('cy', yAt(d.credit_usd || 0));
      creditDot.setAttribute('visibility', 'visible');
      showTooltip(
        evt,
        `${d.bucket}\nDirect API: ${fmtUSD(d.direct_api_usd)}\nCredits: ${fmtUSD(d.credit_usd)}\nSteps: ${d.steps} · Tokens: ${fmtTokens(d.total_tokens)}`
      );
    });
    rect.addEventListener('mouseleave', () => {
      crosshair.setAttribute('visibility', 'hidden');
      directDot.setAttribute('visibility', 'hidden');
      creditDot.setAttribute('visibility', 'hidden');
      hideTooltip();
    });
    svg.appendChild(rect);
  });

  container.appendChild(svg);
}

const TOKEN_SERIES_META = [
  { key: 'cache_read', label: 'Cache Read', field: 'cache_read_tokens', color: '#6366f1' },
  { key: 'input', label: 'Input', field: 'input_tokens', color: '#3b82f6' },
  { key: 'cache_write', label: 'Cache Write', field: 'cache_write_tokens', color: '#f59e0b' },
  { key: 'output', label: 'Output', field: 'output_tokens', color: '#10b981' },
];

function calcCacheHitPct(d) {
  const cr = d.cache_read_tokens || 0;
  const denom = (d.input_tokens || 0) + cr;
  return denom > 0 ? (cr / denom) * 100 : 0;
}

function formatTokenBucketTooltip(d) {
  const hit = calcCacheHitPct(d).toFixed(1);
  const lines = [
    d.bucket,
    `Input: ${fmtTokens(d.input_tokens)}`,
    `Cache Read: ${fmtTokens(d.cache_read_tokens)} (${hit}% hit)`,
  ];
  if ((d.cache_write_tokens || 0) > 0) {
    lines.push(`Cache Write: ${fmtTokens(d.cache_write_tokens)}`);
  }
  lines.push(`Output: ${fmtTokens(d.output_tokens)}`);
  if ((d.thinking_tokens || 0) > 0) {
    lines.push(`Thinking: ${fmtTokens(d.thinking_tokens)}`);
  }
  lines.push(`Total: ${fmtTokens(d.total_tokens)} · ${d.steps} steps`);
  return lines.join('\n');
}

export function renderTokenChart(container, timeseries, opts = {}) {
  clear(container);
  if (!timeseries || timeseries.length === 0) {
    const p = document.createElement('p');
    p.className = 'muted small';
    p.textContent = 'No token usage in this date range.';
    container.appendChild(p);
    return;
  }

  const mode = opts.mode || 'bars';
  const hidden = opts.hiddenSeries || new Set();
  const visibleSeries = TOKEN_SERIES_META.filter((s) => !hidden.has(s.key));
  const seriesToUse = visibleSeries.length > 0 ? visibleSeries : TOKEN_SERIES_META;

  const W = 620, H = 220;
  const padL = 54, padR = 16, padT = 14, padB = 30;
  const plotW = W - padL - padR;
  const plotH = H - padT - padB;
  const svg = svgEl('svg', { viewBox: `0 0 ${W} ${H}`, class: 'chart-svg' });

  const step = Math.max(1, Math.ceil(timeseries.length / 6));

  if (mode === 'cache_rate') {
    const ticks = 4;
    for (let i = 0; i <= ticks; i++) {
      const pct = i * 25;
      const y = padT + plotH * (1 - pct / 100);
      svg.appendChild(svgEl('line', { x1: padL, y1: y, x2: W - padR, y2: y, stroke: '#222d3f', 'stroke-width': 1 }));
      const lbl = svgEl('text', { x: padL - 8, y: y + 4, fill: '#7f8fa8', 'font-size': 10.5, 'text-anchor': 'end' });
      lbl.textContent = `${pct}%`;
      svg.appendChild(lbl);
    }

    const xAt = (i) => timeseries.length === 1 ? padL + plotW / 2 : padL + (i / (timeseries.length - 1)) * plotW;
    const yAt = (pct) => padT + plotH * (1 - Math.max(0, Math.min(100, pct)) / 100);

    const pts = timeseries.map((d, i) => [xAt(i), yAt(calcCacheHitPct(d))]);
    if (pts.length > 1) {
      const lineD = pts.map(([x, y], i) => `${i === 0 ? 'M' : 'L'}${x.toFixed(1)},${y.toFixed(1)}`).join(' ');
      const areaD = `${lineD} L${pts[pts.length - 1][0].toFixed(1)},${(padT + plotH).toFixed(1)} L${pts[0][0].toFixed(1)},${(padT + plotH).toFixed(1)} Z`;
      svg.appendChild(svgEl('path', { d: areaD, fill: '#6366f1', 'fill-opacity': 0.2 }));
      svg.appendChild(svgEl('path', { d: lineD, fill: 'none', stroke: '#6366f1', 'stroke-width': 2.2, 'stroke-linejoin': 'round' }));
    } else if (pts.length === 1) {
      svg.appendChild(svgEl('circle', { cx: pts[0][0], cy: pts[0][1], r: 4.5, fill: '#6366f1' }));
    }

    for (let i = 0; i < timeseries.length; i += step) {
      const lbl = svgEl('text', { x: xAt(i), y: H - 8, fill: '#7f8fa8', 'font-size': 10.5, 'text-anchor': 'middle' });
      lbl.textContent = timeseries[i].bucket.slice(5);
      svg.appendChild(lbl);
    }

    const crosshair = svgEl('line', {
      x1: 0, y1: padT, x2: 0, y2: padT + plotH,
      stroke: '#475569', 'stroke-width': 1, 'stroke-dasharray': '3 3', visibility: 'hidden',
    });
    const activeDot = svgEl('circle', { r: 4.5, fill: '#6366f1', stroke: '#0c1017', 'stroke-width': 1.5, visibility: 'hidden' });
    svg.appendChild(crosshair);
    svg.appendChild(activeDot);

    const sliceW = Math.max(8, plotW / Math.max(1, timeseries.length));
    timeseries.forEach((d, i) => {
      const cx = xAt(i);
      const pct = calcCacheHitPct(d);
      const cy = yAt(pct);
      const hit = svgEl('rect', { x: Math.max(padL, cx - sliceW / 2), y: padT, width: sliceW, height: plotH, fill: 'transparent' });
      hit.addEventListener('mousemove', (evt) => {
        crosshair.setAttribute('x1', cx);
        crosshair.setAttribute('x2', cx);
        crosshair.setAttribute('visibility', 'visible');
        activeDot.setAttribute('cx', cx);
        activeDot.setAttribute('cy', cy);
        activeDot.setAttribute('visibility', 'visible');
        showTooltip(
          evt,
          `${d.bucket}\nCache Hit Rate: ${pct.toFixed(1)}%\nCache Read: ${fmtTokens(d.cache_read_tokens)}\nUncached Input: ${fmtTokens(d.input_tokens)}`
        );
      });
      hit.addEventListener('mouseleave', () => {
        crosshair.setAttribute('visibility', 'hidden');
        activeDot.setAttribute('visibility', 'hidden');
        hideTooltip();
      });
      svg.appendChild(hit);
    });

    container.appendChild(svg);
    return;
  }

  if (mode === 'lines') {
    const maxVal = Math.max(
      1,
      ...timeseries.map((d) => Math.max(0, ...seriesToUse.map((s) => d[s.field] || 0)))
    );
    const ticks = 4;
    for (let i = 0; i <= ticks; i++) {
      const frac = i / ticks;
      const y = padT + plotH * (1 - frac);
      svg.appendChild(svgEl('line', { x1: padL, y1: y, x2: W - padR, y2: y, stroke: '#222d3f', 'stroke-width': 1 }));
      const lbl = svgEl('text', { x: padL - 8, y: y + 4, fill: '#7f8fa8', 'font-size': 10.5, 'text-anchor': 'end' });
      lbl.textContent = fmtTokens(maxVal * frac);
      svg.appendChild(lbl);
    }

    const xAt = (i) => timeseries.length === 1 ? padL + plotW / 2 : padL + (i / (timeseries.length - 1)) * plotW;
    const yAt = (v) => padT + plotH * (1 - Math.max(0, v) / maxVal);

    const activeDots = [];
    for (const s of seriesToUse) {
      const pts = timeseries.map((d, i) => [xAt(i), yAt(d[s.field] || 0)]);
      if (pts.length > 1) {
        const lineD = pts.map(([x, y], i) => `${i === 0 ? 'M' : 'L'}${x.toFixed(1)},${y.toFixed(1)}`).join(' ');
        svg.appendChild(svgEl('path', { d: lineD, fill: 'none', stroke: s.color, 'stroke-width': 2, 'stroke-linejoin': 'round' }));
      } else if (pts.length === 1) {
        svg.appendChild(svgEl('circle', { cx: pts[0][0], cy: pts[0][1], r: 4, fill: s.color }));
      }
      const dot = svgEl('circle', { r: 4, fill: s.color, stroke: '#0c1017', 'stroke-width': 1.5, visibility: 'hidden' });
      svg.appendChild(dot);
      activeDots.push({ series: s, dot });
    }

    for (let i = 0; i < timeseries.length; i += step) {
      const lbl = svgEl('text', { x: xAt(i), y: H - 8, fill: '#7f8fa8', 'font-size': 10.5, 'text-anchor': 'middle' });
      lbl.textContent = timeseries[i].bucket.slice(5);
      svg.appendChild(lbl);
    }

    const crosshair = svgEl('line', {
      x1: 0, y1: padT, x2: 0, y2: padT + plotH,
      stroke: '#475569', 'stroke-width': 1, 'stroke-dasharray': '3 3', visibility: 'hidden',
    });
    svg.appendChild(crosshair);

    const sliceW = Math.max(8, plotW / Math.max(1, timeseries.length));
    timeseries.forEach((d, i) => {
      const cx = xAt(i);
      const hit = svgEl('rect', { x: Math.max(padL, cx - sliceW / 2), y: padT, width: sliceW, height: plotH, fill: 'transparent' });
      hit.addEventListener('mousemove', (evt) => {
        crosshair.setAttribute('x1', cx);
        crosshair.setAttribute('x2', cx);
        crosshair.setAttribute('visibility', 'visible');
        for (const ad of activeDots) {
          ad.dot.setAttribute('cx', cx);
          ad.dot.setAttribute('cy', yAt(d[ad.series.field] || 0));
          ad.dot.setAttribute('visibility', 'visible');
        }
        showTooltip(evt, formatTokenBucketTooltip(d));
      });
      hit.addEventListener('mouseleave', () => {
        crosshair.setAttribute('visibility', 'hidden');
        for (const ad of activeDots) ad.dot.setAttribute('visibility', 'hidden');
        hideTooltip();
      });
      svg.appendChild(hit);
    });

    container.appendChild(svg);
    return;
  }

  // Stacked bars mode (dynamically scaled to visible series).
  const maxTok = Math.max(
    1,
    ...timeseries.map((d) => seriesToUse.reduce((acc, s) => acc + (d[s.field] || 0), 0))
  );
  const ticks = 4;
  for (let i = 0; i <= ticks; i++) {
    const frac = i / ticks;
    const y = padT + plotH * (1 - frac);
    svg.appendChild(svgEl('line', { x1: padL, y1: y, x2: W - padR, y2: y, stroke: '#222d3f', 'stroke-width': 1 }));
    const lbl = svgEl('text', { x: padL - 8, y: y + 4, fill: '#7f8fa8', 'font-size': 10.5, 'text-anchor': 'end' });
    lbl.textContent = fmtTokens(maxTok * frac);
    svg.appendChild(lbl);
  }

  const slotW = plotW / timeseries.length;
  const barW = Math.max(3, Math.min(28, slotW * 0.72));

  timeseries.forEach((d, i) => {
    const slotX = padL + i * slotW;
    const x = slotX + (slotW - barW) / 2;
    const colHighlight = svgEl('rect', {
      x: slotX, y: padT, width: slotW, height: plotH, fill: '#ffffff', 'fill-opacity': 0,
    });
    svg.appendChild(colHighlight);

    let curY = padT + plotH;
    for (const s of seriesToUse) {
      const val = d[s.field] || 0;
      if (val <= 0) continue;
      const h = (val / maxTok) * plotH;
      curY -= h;
      svg.appendChild(svgEl('rect', { x, y: curY, width: barW, height: Math.max(1, h), fill: s.color, rx: 1.5 }));
    }

    const hit = svgEl('rect', { x: slotX, y: padT, width: slotW, height: plotH, fill: 'transparent' });
    hit.addEventListener('mousemove', (evt) => {
      colHighlight.setAttribute('fill-opacity', '0.05');
      showTooltip(evt, formatTokenBucketTooltip(d));
    });
    hit.addEventListener('mouseleave', () => {
      colHighlight.setAttribute('fill-opacity', '0');
      hideTooltip();
    });
    svg.appendChild(hit);

    if (i % step === 0) {
      const lbl = svgEl('text', { x: x + barW / 2, y: H - 8, fill: '#7f8fa8', 'font-size': 10.5, 'text-anchor': 'middle' });
      lbl.textContent = d.bucket.slice(5);
      svg.appendChild(lbl);
    }
  });

  container.appendChild(svg);
}

function donutArcPath(cx, cy, rOuter, rInner, startAngle, endAngle) {
  const x1 = cx + rOuter * Math.cos(startAngle);
  const y1 = cy + rOuter * Math.sin(startAngle);
  const x2 = cx + rOuter * Math.cos(endAngle);
  const y2 = cy + rOuter * Math.sin(endAngle);
  const x3 = cx + rInner * Math.cos(endAngle);
  const y3 = cy + rInner * Math.sin(endAngle);
  const x4 = cx + rInner * Math.cos(startAngle);
  const y4 = cy + rInner * Math.sin(startAngle);
  const largeArc = endAngle - startAngle > Math.PI ? 1 : 0;
  return [
    `M${x1.toFixed(2)},${y1.toFixed(2)}`,
    `A${rOuter},${rOuter} 0 ${largeArc} 1 ${x2.toFixed(2)},${y2.toFixed(2)}`,
    `L${x3.toFixed(2)},${y3.toFixed(2)}`,
    `A${rInner},${rInner} 0 ${largeArc} 0 ${x4.toFixed(2)},${y4.toFixed(2)}`,
    'Z',
  ].join(' ');
}

export function renderTokenDonut(container, slices, opts = {}) {
  clear(container);
  const valid = (slices || []).filter((s) => (s.value || 0) > 0);
  const total = valid.reduce((acc, s) => acc + s.value, 0);
  if (valid.length === 0 || total <= 0) {
    const p = document.createElement('p');
    p.className = 'muted small';
    p.textContent = opts.emptyText || 'No token data to chart.';
    container.appendChild(p);
    return;
  }

  const size = 210;
  const cx = size / 2;
  const cy = size / 2;
  const rInner = 55;
  const rOuter = 84;
  const rHover = 90;

  const svg = svgEl('svg', { viewBox: `0 0 ${size} ${size}`, class: 'donut-svg' });

  const defaultTitle = opts.centerTitle || 'Total';
  const defaultVal = opts.centerValue || fmtTokens(total);
  const defaultSub = opts.centerSub || '';

  const centerTitle = svgEl('text', { x: cx, y: cy - 12, fill: '#8b9ab2', 'font-size': 10.5, 'text-anchor': 'middle' });
  centerTitle.textContent = defaultTitle.length > 16 ? `${defaultTitle.slice(0, 15)}…` : defaultTitle;
  const centerVal = svgEl('text', { x: cx, y: cy + 10, fill: '#e6ecf5', 'font-size': 18, 'font-weight': 700, 'text-anchor': 'middle' });
  centerVal.textContent = defaultVal;
  const centerSub = svgEl('text', { x: cx, y: cy + 27, fill: '#8b9ab2', 'font-size': 10.5, 'text-anchor': 'middle' });
  centerSub.textContent = defaultSub;

  const resetCenter = () => {
    centerTitle.textContent = defaultTitle.length > 16 ? `${defaultTitle.slice(0, 15)}…` : defaultTitle;
    centerVal.textContent = defaultVal;
    centerSub.textContent = defaultSub;
  };

  if (valid.length === 1) {
    const s = valid[0];
    const midR = (rOuter + rInner) / 2;
    const baseW = rOuter - rInner;
    const hoverW = rHover - rInner;
    const ring = svgEl('circle', {
      cx,
      cy,
      r: midR,
      fill: 'none',
      stroke: s.color,
      'stroke-width': baseW,
      class: typeof opts.onSelect === 'function' ? 'clickable-shape' : '',
    });
    ring.addEventListener('mousemove', (evt) => {
      ring.setAttribute('stroke-width', hoverW);
      centerTitle.textContent = s.label.length > 16 ? `${s.label.slice(0, 15)}…` : s.label;
      centerVal.textContent = fmtTokens(s.value);
      centerSub.textContent = '100.0%';
      showTooltip(evt, s.tooltip || `${s.label}: ${fmtTokens(s.value)} (100.0%)`);
    });
    ring.addEventListener('mouseleave', () => {
      ring.setAttribute('stroke-width', baseW);
      resetCenter();
      hideTooltip();
    });
    if (typeof opts.onSelect === 'function') {
      ring.addEventListener('click', () => opts.onSelect(s));
    }
    svg.appendChild(ring);
  } else {
    let angle = -Math.PI / 2;
    for (const s of valid) {
      const frac = s.value / total;
      const span = frac * Math.PI * 2;
      const start = angle;
      const end = angle + span;
      angle = end;
      const pct = (frac * 100).toFixed(1);

      const dBase = donutArcPath(cx, cy, rOuter, rInner, start, end);
      const dHover = donutArcPath(cx, cy, rHover, rInner, start, end);
      const slicePath = svgEl('path', {
        d: dBase,
        fill: s.color,
        stroke: '#141a24',
        'stroke-width': 1.5,
        class: typeof opts.onSelect === 'function' ? 'clickable-shape' : '',
      });
      slicePath.addEventListener('mousemove', (evt) => {
        slicePath.setAttribute('d', dHover);
        centerTitle.textContent = s.label.length > 16 ? `${s.label.slice(0, 15)}…` : s.label;
        centerVal.textContent = fmtTokens(s.value);
        centerSub.textContent = `${pct}%`;
        showTooltip(evt, s.tooltip || `${s.label}: ${fmtTokens(s.value)} (${pct}%)`);
      });
      slicePath.addEventListener('mouseleave', () => {
        slicePath.setAttribute('d', dBase);
        resetCenter();
        hideTooltip();
      });
      if (typeof opts.onSelect === 'function') {
        slicePath.addEventListener('click', () => opts.onSelect(s));
      }
      svg.appendChild(slicePath);
    }
  }

  svg.appendChild(centerTitle);
  svg.appendChild(centerVal);
  svg.appendChild(centerSub);
  container.appendChild(svg);
}

function rowMetricValue(r, metric, visibleSeries) {
  switch (metric) {
    case 'tokens':
      return visibleSeries.reduce((acc, s) => acc + (r[s.field] || 0), 0);
    case 'input':
      return r.input_tokens || 0;
    case 'cache_read':
      return r.cache_read_tokens || 0;
    case 'output':
      return r.output_tokens || 0;
    case 'steps':
      return r.steps || 0;
    default:
      return r.active_usd || 0;
  }
}

export function renderHorizontalBreakdown(container, rows, opts = {}) {
  clear(container);
  if (!rows || rows.length === 0) return;

  const hidden = opts.hiddenSeries || new Set();
  const visibleSeries = TOKEN_SERIES_META.filter((s) => !hidden.has(s.key));
  const seriesToUse = visibleSeries.length > 0 ? visibleSeries : TOKEN_SERIES_META;

  let metric = opts.metric || 'usd';
  if (metric === 'usd' && !rows.some((r) => (r.active_usd || 0) > 0)) {
    metric = 'tokens';
  }

  const sorted = [...rows].sort((a, b) => {
    const va = rowMetricValue(a, metric, seriesToUse);
    const vb = rowMetricValue(b, metric, seriesToUse);
    if (vb !== va) return vb - va;
    if ((b.total_tokens || 0) !== (a.total_tokens || 0)) return (b.total_tokens || 0) - (a.total_tokens || 0);
    return String(a.key).localeCompare(String(b.key));
  });

  const top = sorted.slice(0, 10);
  const maxVal = Math.max(0.0001, ...top.map((r) => rowMetricValue(r, metric, seriesToUse)));
  const rowH = 28;
  const W = 900, H = top.length * rowH + 8;
  const labelW = 220, valW = 96;
  const barMaxW = W - labelW - valW - 18;

  const singleColors = {
    input: '#3b82f6',
    cache_read: '#6366f1',
    output: '#10b981',
    steps: '#8b5cf6',
  };

  const svg = svgEl('svg', { viewBox: `0 0 ${W} ${H}`, class: 'chart-svg' });
  top.forEach((r, idx) => {
    const y = idx * rowH + 4;
    const val = rowMetricValue(r, metric, seriesToUse);
    const isSelected = Boolean(opts.selectedKey) && r.key === opts.selectedKey;

    const rowBg = svgEl('rect', {
      x: 2,
      y,
      width: W - 4,
      height: rowH - 2,
      rx: 6,
      fill: isSelected ? '#1e293b' : '#ffffff',
      'fill-opacity': isSelected ? 0.9 : 0,
      stroke: isSelected ? '#3b82f6' : 'none',
      'stroke-width': 1,
    });
    svg.appendChild(rowBg);

    const lbl = svgEl('text', { x: labelW - 10, y: y + 17, fill: isSelected ? '#ffffff' : '#cbd5e1', 'font-size': 12, 'text-anchor': 'end' });
    lbl.textContent = r.key.length > 29 ? `${r.key.slice(0, 28)}…` : r.key;
    svg.appendChild(lbl);

    svg.appendChild(svgEl('rect', { x: labelW, y: y + 6, width: barMaxW, height: 14, fill: '#1b2331', rx: 4 }));

    if (metric === 'tokens') {
      let curX = labelW;
      for (const s of seriesToUse) {
        const segVal = r[s.field] || 0;
        if (segVal <= 0) continue;
        const segW = Math.max(1.5, (segVal / maxVal) * barMaxW);
        svg.appendChild(svgEl('rect', { x: curX, y: y + 6, width: segW, height: 14, fill: s.color, rx: 2 }));
        curX += segW;
      }
    } else {
      const barColor = metric === 'usd' ? (r.priced ? '#3b82f6' : '#f59e0b') : (singleColors[metric] || '#3b82f6');
      const w = val > 0 ? Math.max(2, (val / maxVal) * barMaxW) : 0;
      if (w > 0) {
        svg.appendChild(svgEl('rect', { x: labelW, y: y + 6, width: w, height: 14, fill: barColor, rx: 4 }));
      }
    }

    const isUnidentifiedNoVal = typeof opts.isUnidentified === 'function' && opts.isUnidentified(r) && !r.priced;
    const valLbl = svgEl('text', { x: labelW + barMaxW + 10, y: y + 17, fill: '#94a3b8', 'font-size': 11.5 });
    if (metric === 'usd') valLbl.textContent = isUnidentifiedNoVal ? '—' : fmtUSD(val);
    else if (metric === 'steps') valLbl.textContent = `${val.toLocaleString()} steps`;
    else valLbl.textContent = fmtTokens(val);
    svg.appendChild(valLbl);

    const hit = svgEl('rect', {
      x: 0,
      y,
      width: W,
      height: rowH,
      fill: 'transparent',
      class: typeof opts.onSelect === 'function' ? 'clickable-shape' : '',
    });
    const hitPct = calcCacheHitPct(r).toFixed(1);
    const tipLines = [
      r.key,
      `Total: ${fmtTokens(r.total_tokens)} · ${r.steps} steps`,
      `Input: ${fmtTokens(r.input_tokens)} · Cache Read: ${fmtTokens(r.cache_read_tokens)} (${hitPct}% hit)`,
    ];
    if ((r.cache_write_tokens || 0) > 0) tipLines.push(`Cache Write: ${fmtTokens(r.cache_write_tokens)}`);
    tipLines.push(`Output: ${fmtTokens(r.output_tokens)}${(r.thinking_tokens || 0) > 0 ? ` · Thinking: ${fmtTokens(r.thinking_tokens)}` : ''}`);
    tipLines.push(`Est. Value: ${isUnidentifiedNoVal ? '— (unidentified model)' : fmtUSD(r.active_usd)}${typeof opts.onSelect === 'function' ? ' (click to filter)' : ''}`);

    hit.addEventListener('mousemove', (evt) => {
      if (!isSelected) rowBg.setAttribute('fill-opacity', '0.05');
      showTooltip(evt, tipLines.join('\n'));
    });
    hit.addEventListener('mouseleave', () => {
      if (!isSelected) rowBg.setAttribute('fill-opacity', '0');
      hideTooltip();
    });
    if (typeof opts.onSelect === 'function') {
      hit.addEventListener('click', () => opts.onSelect(r));
    }
    svg.appendChild(hit);
  });

  container.appendChild(svg);
}
