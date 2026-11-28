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
  const y = Math.max(10, evt.clientY - 56);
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

export function renderLegend(container, items) {
  clear(container);
  for (const item of items) {
    const span = document.createElement('span');
    span.className = 'legend-item';
    const dot = document.createElement('span');
    dot.className = 'legend-dot';
    dot.style.background = item.color;
    span.appendChild(dot);
    span.appendChild(document.createTextNode(item.label));
    container.appendChild(span);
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

  // Horizontal grid lines.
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

  // X-axis labels (up to 6 evenly spaced).
  const step = Math.max(1, Math.ceil(timeseries.length / 6));
  for (let i = 0; i < timeseries.length; i += step) {
    const lbl = svgEl('text', { x: xAt(i), y: H - 8, fill: '#7f8fa8', 'font-size': 10.5, 'text-anchor': 'middle' });
    lbl.textContent = timeseries[i].bucket.slice(5);
    svg.appendChild(lbl);
  }

  // Hover hit zones.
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
      showTooltip(
        evt,
        `${d.bucket}\nDirect API: ${fmtUSD(d.direct_api_usd)}\nCredits: ${fmtUSD(d.credit_usd)}\nSteps: ${d.steps} · Tokens: ${fmtTokens(d.total_tokens)}`
      );
    });
    rect.addEventListener('mouseleave', hideTooltip);
    svg.appendChild(rect);
  });

  container.appendChild(svg);
}

export function renderTokenChart(container, timeseries) {
  clear(container);
  if (!timeseries || timeseries.length === 0) {
    const p = document.createElement('p');
    p.className = 'muted small';
    p.textContent = 'No token usage in this date range.';
    container.appendChild(p);
    return;
  }

  const W = 620, H = 220;
  const padL = 54, padR = 16, padT = 14, padB = 30;
  const plotW = W - padL - padR;
  const plotH = H - padT - padB;

  const maxTok = Math.max(1, ...timeseries.map((d) => d.total_tokens || 0));
  const svg = svgEl('svg', { viewBox: `0 0 ${W} ${H}`, class: 'chart-svg' });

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
  const step = Math.max(1, Math.ceil(timeseries.length / 6));

  timeseries.forEach((d, i) => {
    const x = padL + i * slotW + (slotW - barW) / 2;
    let curY = padT + plotH;
    const segments = [
      { val: d.cache_read_tokens || 0, color: '#6366f1' },
      { val: (d.input_tokens || 0) + (d.cache_write_tokens || 0), color: '#3b82f6' },
      { val: d.output_tokens || 0, color: '#10b981' },
    ];
    for (const seg of segments) {
      if (seg.val <= 0) continue;
      const h = (seg.val / maxTok) * plotH;
      curY -= h;
      svg.appendChild(svgEl('rect', { x, y: curY, width: barW, height: Math.max(1, h), fill: seg.color, rx: 1.5 }));
    }

    const hit = svgEl('rect', { x: padL + i * slotW, y: padT, width: slotW, height: plotH, fill: 'transparent' });
    hit.addEventListener('mousemove', (evt) => {
      showTooltip(
        evt,
        `${d.bucket}\nInput: ${fmtTokens(d.input_tokens)}\nCache Read: ${fmtTokens(d.cache_read_tokens)}\nOutput: ${fmtTokens(d.output_tokens)}\nTotal: ${fmtTokens(d.total_tokens)}`
      );
    });
    hit.addEventListener('mouseleave', hideTooltip);
    svg.appendChild(hit);

    if (i % step === 0) {
      const lbl = svgEl('text', { x: x + barW / 2, y: H - 8, fill: '#7f8fa8', 'font-size': 10.5, 'text-anchor': 'middle' });
      lbl.textContent = d.bucket.slice(5);
      svg.appendChild(lbl);
    }
  });

  container.appendChild(svg);
}

export function renderHorizontalBreakdown(container, rows) {
  clear(container);
  if (!rows || rows.length === 0) return;

  const top = rows.slice(0, 8);
  const maxVal = Math.max(0.0001, ...top.map((r) => r.active_usd > 0 ? r.active_usd : r.total_tokens));
  const useUSD = top.some((r) => r.active_usd > 0);
  const rowH = 26;
  const W = 900, H = top.length * rowH + 8;
  const labelW = 210, valW = 90;
  const barMaxW = W - labelW - valW - 16;

  const svg = svgEl('svg', { viewBox: `0 0 ${W} ${H}`, class: 'chart-svg' });
  top.forEach((r, idx) => {
    const y = idx * rowH + 4;
    const metric = useUSD ? r.active_usd : r.total_tokens;
    const w = Math.max(2, (metric / maxVal) * barMaxW);

    const lbl = svgEl('text', { x: labelW - 10, y: y + 14, fill: '#cbd5e1', 'font-size': 12, 'text-anchor': 'end' });
    lbl.textContent = r.key.length > 28 ? `${r.key.slice(0, 27)}…` : r.key;
    svg.appendChild(lbl);

    svg.appendChild(svgEl('rect', { x: labelW, y: y + 3, width: barMaxW, height: 14, fill: '#1b2331', rx: 4 }));
    svg.appendChild(svgEl('rect', {
      x: labelW,
      y: y + 3,
      width: w,
      height: 14,
      fill: r.priced ? '#3b82f6' : '#f59e0b',
      rx: 4,
    }));

    const valLbl = svgEl('text', { x: labelW + barMaxW + 8, y: y + 14, fill: '#94a3b8', 'font-size': 11.5 });
    valLbl.textContent = useUSD ? fmtUSD(r.active_usd) : fmtTokens(r.total_tokens);
    svg.appendChild(valLbl);
  });

  container.appendChild(svg);
}
