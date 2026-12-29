// gex-exposure.js - the Gamma (GEX) Exposure tab. Was an inline script in
// gex_exposure.html; it reads its page data from the JSON island the
// handler renders (#gex-expo-data: market, scrub grid, the initial exposure
// blob), so the page ships no inline JavaScript.
const GEX_EXPO_PAGE = JSON.parse(document.getElementById('gex-expo-data').textContent);
  const gexExpoInit = GEX_EXPO_PAGE.expo;
  const GEX_EXPO_MARKET = GEX_EXPO_PAGE.market;
  // gexExpoData is the ACTIVE blob: the page-load book, or a fetch from
  // /gex/exposure/data (an expiry slice, a bucket re-aggregation, or a
  // scrub slot). gexExpoChrome owns the page CHROME - levels, regime,
  // today, the expiry strip and bucket options - i.e. the moment being
  // viewed: live filter fetches never touch it (their blobs carry no
  // levels), while at-bearing fetches (scrub slots) replace it wholesale.
  let gexExpoData = gexExpoInit;
  let gexExpoChrome = gexExpoInit;
  // The viewed moment: '' = live, else the ?at= wire value (unix seconds
  // from the scrub, incl. its +120s fetch buffer; or the page-load param).
  // Single source of truth for URL sync and data fetches.
  const GEX_EXPO_AT0 = (function () {
    const v = new URLSearchParams(location.search).get('at') || '';
    return /^\d+$|^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/.test(v) ? v : '';
  })();
  let gexExpoAt = GEX_EXPO_AT0;
  let gexExpoAppliedAt = GEX_EXPO_AT0; // moment the ACTIVE blob answers
  // Multi-select expiry filter: gexExpoSel is what the chips show
  // (optimistic, updated on click), gexExpoApplied is the set the ACTIVE
  // blob was fetched for - they differ only while a fetch is in flight.
  let gexExpoSel = [];     // ISO dates, chip-strip order
  let gexExpoApplied = []; // set matching gexExpoData; [] = whole book
  // Bucket width control (index points): 0 = the page-load native grid,
  // else an engine-valid coarser multiple. Same optimistic/applied split.
  let gexExpoBucket = 0;
  let gexExpoAppliedBucket = 0;
  let gexExpoKey = 'all';
  let gexExpoZoom = null;  // {lo, hi} price window, in DISPLAY units; null = auto fit
  let gexExpoFit = null;   // full strike range of the ACTIVE profile
  let gexExpoView = null;  // {lo, hi, padT, padB, H} written by every render
  const GEX_EXPO_PAD = 16;
  // Index display mode: divide every price by the blob's ratio so strikes
  // read as the engine published them (SPX/NDX) - the denomination MenthorQ
  // and the option chain use. Persisted; ignored when the blob is
  // index-denominated anyway (ratio 0).
  let gexExpoIdxMode = false;
  try { gexExpoIdxMode = localStorage.getItem('gxeDenomIdx') === '1'; } catch (e) { /* private mode */ }

  function gexExpoProfile() { return gexExpoData.profiles[gexExpoKey] || null; }
  // Divisor from blob units (futures when ratio > 0) to display units.
  function gexExpoDiv() {
    const r = gexExpoData.ratio || 0;
    return (gexExpoIdxMode && r > 0) ? r : 1;
  }

  // Landing view: spot +/- 3x today's expected move when the blob carries
  // one (the band the session is priced to - the same window the Overview
  // tab lands on), else spot +/- 15 buckets (MenthorQ-like). Clamped to the
  // fit; wheel-out / dblclick reach the full strike range.
  function gexExpoSeedZoom() {
    const p = gexExpoProfile();
    if (!p || !p.strikes.length) { gexExpoZoom = null; return; }
    const dv = gexExpoDiv();
    const bw = (gexExpoData.bucketWidth || 1) / dv;
    const spot = gexExpoData.spot / dv;
    const half = gexExpoData.em > 0 ? 3 * gexExpoData.em / dv : 15 * bw;
    const lo = Math.max(p.strikes[0] / dv - bw / 2, spot - half);
    const hi = Math.min(p.strikes[p.strikes.length - 1] / dv + bw / 2, spot + half);
    gexExpoZoom = hi > lo ? { lo: lo, hi: hi } : null;
  }

  function fmtB(v) {
    const a = Math.abs(v);
    if (a >= 1e9 || a === 0) return (v / 1e9).toFixed(1) + 'B';
    if (a >= 1e6) return (v / 1e6).toFixed(0) + 'M';
    return v.toFixed(0);
  }

  // Contract counts for the column labels: 850, 12.4k, 1.2M.
  function fmtCount(v) {
    const a = Math.abs(v);
    if (a >= 999500) return (a / 1e6).toFixed(1) + 'M';
    if (a >= 1000) return (a / 1e3).toFixed(a >= 99950 ? 0 : 1) + 'k';
    return a.toFixed(0);
  }

  function renderExpo() {
    const host = document.getElementById('gxe-chart');
    if (!host) return;
    const p = gexExpoProfile();
    if (!p || !p.strikes.length) {
      gexExpoFit = null; gexExpoView = null;
      host.innerHTML = '<div class="muted" style="padding:24px; text-align:center;">No data in this profile.</div>';
      return;
    }
    const cs = getComputedStyle(document.documentElement);
    const cv = (n, fb) => cs.getPropertyValue(n).trim() || fb;
    const pos = cv('--pos', '#16a34a'), neg = cv('--neg', '#dc2626');
    const accent = cv('--accent', '#0d9488'), muted = cv('--fg-muted', '#71717a');
    const grid = cv('--border', '#e4e4e7'), flipColor = cv('--group', '#7c3aed');

    const W = Math.max(480, host.clientWidth || 900);
    const H = Math.max(480, host.clientHeight || 700);
    const padT = GEX_EXPO_PAD + 14, padB = GEX_EXPO_PAD;
    // dv converts blob prices to display units (1 in futures mode, the
    // ratio in index mode); K() is the display strike for row i. GEX
    // magnitudes are denomination-free - only the price axis converts.
    const dv = gexExpoDiv();
    const ratio = gexExpoData.ratio || 0;
    const idxName = gexExpoChrome.indexName || 'index';
    const K = (i) => p.strikes[i] / dv;
    const bw = (gexExpoData.bucketWidth || 1) / dv;
    const spot = gexExpoData.spot / dv;
    // Counterpart readout for tooltips: the OTHER denomination, so MQ /
    // option-chain cross-reference never needs arithmetic.
    const alt = (v) => {
      if (!ratio) return '';
      return gexExpoIdxMode ? ' · fut ' + (v * ratio).toFixed(2) : ' · ' + idxName + ' ' + (v / ratio).toFixed(1);
    };
    // Right columns render OI (contract counts) when the engine serves it;
    // the GEX split then lives in the tooltip only.
    const useOI = !!(p.callOi && p.putOi && p.callOi.length === p.strikes.length);
    const callOf = (i) => useOI ? p.callOi[i] : p.call[i];
    const putOf = (i) => useOI ? p.putOi[i] : p.put[i];
    const fmtSide = useOI ? ((v) => Math.abs(v).toLocaleString()) : fmtB;

    // Fit spans the profile's strikes plus half a bucket each side.
    const fitLo = K(0) - bw / 2, fitHi = K(p.strikes.length - 1) + bw / 2;
    gexExpoFit = { lo: fitLo, hi: fitHi };
    const z = gexExpoZoom;
    const lo = z ? z.lo : fitLo, hi = z ? z.hi : fitHi;
    const y = (v) => padT + (hi - v) / (hi - lo) * (H - padT - padB);

    // Geometry: price gutter left, bars center, call/put columns right.
    const gutter = 70;
    // The columns take a share of the width; from 80px up they also have
    // room for values, reserved beside the longest bar.
    const colGap = 8;
    const colW = Math.max(40, Math.min(200, Math.round(W * 0.135)));
    const sideRoom = colW >= 80 ? 36 : 0;
    const colX = W - 2 * colW - colGap - 4;
    const x0 = gutter, x1 = colX - 8;
    const xZero = (x0 + x1) / 2;

    // Visible rows + shared scales over the VISIBLE window (rescale-on-zoom).
    const vis = [];
    let maxNet = 0, maxSide = 0;
    for (let i = 0; i < p.strikes.length; i++) {
      const s = K(i);
      if (s + bw / 2 < lo || s - bw / 2 > hi) continue;
      vis.push(i);
      maxNet = Math.max(maxNet, Math.abs(p.net[i]));
      maxSide = Math.max(maxSide, Math.abs(callOf(i)), Math.abs(putOf(i)));
    }
    const halfW = (x1 - x0) / 2 - 4;
    const netScale = maxNet > 0 ? halfW / maxNet : 0;
    const sideScale = maxSide > 0 ? (colW - 3 - sideRoom) / maxSide : 0;

    const parts = [];

    // Price ticks: a nice step targeting one line per ~30px of chart
    // height - a fixed ~12-line budget left prices far apart on the tall
    // viewport-filling chart; density now follows the pixels available.
    const span = hi - lo;
    const maxTicks = Math.max(8, Math.floor((H - padT - padB) / 26));
    const steps = [1, 2, 5, 10, 25, 50, 100, 250, 500, 1000];
    let step = steps[steps.length - 1];
    for (const st of steps) { if (span / st <= maxTicks) { step = st; break; } }
    for (let v = Math.ceil(lo / step) * step; v <= hi; v += step) {
      const yy = y(v);
      parts.push(`<line x1="${x0}" y1="${yy}" x2="${x1}" y2="${yy}" stroke="${grid}" stroke-width="1" opacity="0.5"/>`);
      parts.push(`<text class="num" x="${gutter - 8}" y="${yy + 3.5}" text-anchor="end">${v.toFixed(0)}</text>`);
    }

    // Column headers + zero axes. Wide columns name the unit in the header,
    // narrow ones only in its tooltip.
    const colTip = useOI ? 'open interest (contracts)' : 'GEX contribution';
    const colUnit = sideRoom ? (useOI ? ' OI' : ' GEX') : '';
    parts.push(`<text class="colhead" x="${xZero}" y="${padT - 5}" text-anchor="middle">NET GEX</text>`);
    parts.push(`<text class="colhead" x="${colX + colW / 2}" y="${padT - 5}" text-anchor="middle">CALL${colUnit}<title>call ${colTip}</title></text>`);
    parts.push(`<text class="colhead" x="${colX + colW + colGap + colW / 2}" y="${padT - 5}" text-anchor="middle">PUT${colUnit}<title>put ${colTip}</title></text>`);
    parts.push(`<line x1="${xZero}" y1="${padT}" x2="${xZero}" y2="${H - padB}" stroke="${grid}" stroke-width="1"/>`);
    parts.push(`<line x1="${colX}" y1="${padT}" x2="${colX}" y2="${H - padB}" stroke="${grid}" stroke-width="1"/>`);
    parts.push(`<line x1="${colX + colW + colGap}" y1="${padT}" x2="${colX + colW + colGap}" y2="${H - padB}" stroke="${grid}" stroke-width="1"/>`);

    // Bars + bands (tooltip targets). Bands cover the full width so one
    // hover target serves the bar, the columns and the price.
    const rgbaBar = (hex, a) => {
      const h = hex.replace('#', '');
      const n = parseInt(h.length === 3 ? h.split('').map(x => x + x).join('') : h, 16);
      return `rgba(${(n >> 16) & 255},${(n >> 8) & 255},${n & 255},${a})`;
    };
    vis.forEach((i) => {
      const s = K(i), v = p.net[i];
      const yTop = Math.max(padT, y(s + bw / 2));
      const yBot = Math.min(H - padB, y(s - bw / 2));
      let hRow = yBot - yTop;
      if (hRow <= 0) return;
      const gap = hRow >= 3 ? 1 : 0;
      const by = yTop + gap / 2, bh = Math.max(1, hRow - gap);
      const color = v >= 0 ? pos : neg;
      const len = Math.abs(v) * netScale;
      const bx = v >= 0 ? xZero : xZero - len;
      const d = s - spot;
      let tip = `${s.toFixed(2)}${alt(s)} · net ${fmtB(v)} · call ${fmtB(p.call[i])} · put ${fmtB(p.put[i])}`;
      if (useOI) tip += ` · OI ${fmtSide(p.callOi[i])}c/${fmtSide(p.putOi[i])}p`;
      tip += ` · ${d >= 0 ? '+' : ''}${d.toFixed(1)} pts from spot`;
      let band = `<g class="gxe-band"><rect class="bg" x="0" y="${yTop}" width="${W}" height="${hRow}"></rect>`;
      if (len > 0.4) band += `<rect x="${bx}" y="${by}" width="${len}" height="${bh}" fill="${rgbaBar(color, 0.6)}" stroke="${color}" stroke-width="0.5"/>`;
      const cl = Math.abs(callOf(i)) * sideScale, pl = Math.abs(putOf(i)) * sideScale;
      if (cl > 0.4) band += `<rect x="${colX + 1}" y="${by}" width="${cl}" height="${bh}" fill="${rgbaBar(pos, 0.55)}"/>`;
      if (pl > 0.4) band += `<rect x="${colX + colW + colGap + 1}" y="${by}" width="${pl}" height="${bh}" fill="${rgbaBar(neg, 0.55)}"/>`;
      band += `<title>${tip}</title></g>`;
      parts.push(band);
    });

    // Value labels: up to 8 largest visible bars, >=11px apart.
    // Collected and drawn last, so no level or spot line strikes a number.
    const values = [];
    const byMag = vis.slice().sort((a, b) => Math.abs(p.net[b]) - Math.abs(p.net[a]));
    const kept = [];
    for (const i of byMag) {
      if (kept.length >= 8) break;
      const cy = (y(K(i) + bw / 2) + y(K(i) - bw / 2)) / 2;
      if (kept.some((k) => Math.abs(k - cy) < 11)) continue;
      kept.push(cy);
      const v = p.net[i];
      const len = Math.abs(v) * netScale;
      if (len < 12) continue;
      const color = v >= 0 ? pos : neg;
      // Labels sit at the bar tip, outside the bar - but a bar reaching
      // the plot edge would push its label into the price gutter (left)
      // or the CALL/PUT columns (right), colliding with axis text. Flip
      // such labels INSIDE the bar tip; the text halo keeps them legible.
      const txt = fmtB(v);
      const est = txt.length * 5.8;
      let anchor = v >= 0 ? 'start' : 'end';
      let tx = v >= 0 ? xZero + len + 4 : xZero - len - 4;
      let inbar = false;
      if (v < 0 && tx - est < x0) { tx = Math.max(x0 + 2, xZero - len) + 4; anchor = 'start'; inbar = true; }
      else if (v >= 0 && tx + est > x1) { tx = Math.min(x1 - 2, xZero + len) - 4; anchor = 'end'; inbar = true; }
      values.push(`<text class="num${inbar ? ' inbar' : ''}" x="${tx}" y="${cy + 3.5}" text-anchor="${anchor}" fill="${color}" font-size="9.5">${txt}</text>`);
    }

    // Values on the largest calls and puts in view: up to 6 a column, those
    // at least a quarter of the longest bar, >=11px apart.
    if (sideRoom) {
      [[callOf, colX], [putOf, colX + colW + colGap]].forEach(([sideOf, cx]) => {
        const at = [];
        for (const i of vis.slice().sort((a, b) => Math.abs(sideOf(b)) - Math.abs(sideOf(a)))) {
          const v = Math.abs(sideOf(i));
          if (at.length >= 6 || v === 0 || v < maxSide / 4) break;
          const cy = y(K(i));
          if (cy < padT + 4 || cy > H - padB - 4 || at.some((k) => Math.abs(k - cy) < 11)) continue;
          at.push(cy);
          values.push(`<text class="num" x="${cx + v * sideScale + 5}" y="${cy + 3.5}">${useOI ? fmtCount(v) : fmtB(v)}</text>`);
        }
      });
    }

    // Level lines + labels. They come from the CHROME blob (the
    // viewed moment - page load, or the scrubbed slot): pick the family by
    // the active profile, or under an expiry filter show the whole-book
    // structure (0DTE family when the filtered date IS the viewed day -
    // those walls belong to exactly that book). Skip the overlay entirely
    // if the data blob is in a different denomination than the chrome
    // (basis went cold between the chrome's moment and the fetch).
    // A label sits in the net plot, on the side the bars around it leave
    // free, so it never covers the columns or a bar's value. The spot pill
    // holds its place on the left.
    const spotPillY = Math.max(padT + 8, Math.min(H - padB - 8, y(spot)));
    const placed = { left: [spotPillY + 7, spotPillY - 4], right: [] };
    const freeSide = (v) => {
      let l = 0, r = 0;
      vis.forEach((i) => {
        if (Math.abs(y(K(i)) - y(v)) > 24) return;
        if (p.net[i] < 0) l = Math.max(l, -p.net[i]); else r = Math.max(r, p.net[i]);
      });
      return l <= r ? 'left' : 'right';
    };
    const styles = {
      flip:  { color: flipColor, dash: '6 4' },
      flipI: { color: flipColor, dash: '1 3' },
      flip0: { color: flipColor, dash: '3 3' },
      cw:    { color: pos, dash: '6 4' },
      pw:    { color: neg, dash: '6 4' },
      gw:    { color: muted, dash: '4 3' },
      em:    { color: muted, dash: '1 4' }, /* 1Di band edges: lightest */
    };
    const levelFam = gexExpoApplied.length
      ? (gexExpoApplied.length === 1 && gexExpoApplied[0] === gexExpoChrome.today ? '0dte' : 'all')
      : gexExpoKey;
    const levels = gexExpoData.denom === gexExpoChrome.denom ? (gexExpoChrome.levels || []) : [];
    levels.forEach((l) => {
      if (l.family !== levelFam) return;
      const lv = l.v / dv;
      if (lv < lo || lv > hi) return;
      const st = styles[l.kind] || styles.gw;
      const yy = y(lv);
      parts.push(`<line x1="${x0}" y1="${yy}" x2="${W - 2}" y2="${yy}" stroke="${st.color}" stroke-width="1.1" stroke-dasharray="${st.dash}"/>`);
      const side = freeSide(lv);
      let ty = yy - 3;
      const taken = (at) => placed[side].some((pp) => Math.abs(at - pp) < 11);
      // Above its line, else just below it, else stacked further up.
      if (taken(ty) && !taken(yy + 10) && yy + 10 < H - padB) ty = yy + 10;
      // Highest first: moving up past one label may land on the next.
      placed[side].sort((a, b) => b - a).forEach((pp) => { if (Math.abs(ty - pp) < 11) ty = pp - 11; });
      placed[side].push(ty);
      const d = lv - spot;
      parts.push(`<text class="num" x="${side === 'left' ? x0 + 6 : x1 - 4}" y="${ty}" text-anchor="${side === 'left' ? 'start' : 'end'}" fill="${st.color}">${l.label}${l.gex ? ' ' + l.gex : ''} · ${lv.toFixed(2)}<title>${d >= 0 ? '+' : ''}${d.toFixed(1)} pts from spot${alt(lv)}</title></text>`);
    });

    // Spot line + pill (clamped to the window edge when panned away).
    {
      const sy = Math.max(padT, Math.min(H - padB, y(spot)));
      parts.push(`<line x1="${x0}" y1="${sy}" x2="${W - 2}" y2="${sy}" stroke="${accent}" stroke-width="1.5"/>`);
      const txt = 'spot ' + spot.toFixed(2);
      const pw2 = txt.length * 6.1 + 14;
      const py = spotPillY;
      // Solid backing first: the pill sits ON the spot line (and often near
      // dashed levels), and a translucent fill let them strike the text.
      const bg = cv('--bg-elev', '#ffffff');
      parts.push(`<rect x="${x0 + 4}" y="${py - 8}" width="${pw2}" height="16" rx="8" fill="${bg}"/>`);
      parts.push(`<rect x="${x0 + 4}" y="${py - 8}" width="${pw2}" height="16" rx="8" fill="${rgbaBar(accent, 0.12)}" stroke="${accent}" stroke-width="1"/>`);
      parts.push(`<text class="num" x="${x0 + 11}" y="${py + 3.5}" fill="${accent}">${txt}<title>${alt(spot) ? alt(spot).slice(3) : ''}</title></text>`);
    }

    parts.push(...values);

    // Edge counts when zoomed: how many strikes sit outside the window.
    if (z) {
      let up = 0, down = 0;
      for (let i = 0; i < p.strikes.length; i++) {
        if (K(i) - bw / 2 > hi) up++;
        else if (K(i) + bw / 2 < lo) down++;
      }
      const sfx = (n) => n === 1 ? 'strike' : 'strikes';
      if (up) parts.push(`<text x="${xZero}" y="${padT + 10}" text-anchor="middle">▲ ${up} ${sfx(up)} above</text>`);
      if (down) parts.push(`<text x="${xZero}" y="${H - padB - 3}" text-anchor="middle">▼ ${down} ${sfx(down)} below</text>`);
    }

    // Mouse crosshair: a horizontal line with the price pinned in the
    // axis gutter, moved by a single group transform per pointer event
    // (no re-render). Hidden until the pointer enters the plot area.
    parts.push(`<g class="gxe-xhair" style="display:none"><line x1="${x0}" y1="0" x2="${W - 2}" y2="0" stroke="${muted}" stroke-width="1" stroke-dasharray="3 3"/><rect x="2" y="-8" width="${gutter - 6}" height="16" rx="4" fill="${cv('--bg-elev', '#ffffff')}" stroke="${grid}"/><text class="num" x="${gutter - 8}" y="3.5" text-anchor="end" fill="${accent}"></text></g>`);
    host.innerHTML = `<svg class="gxe-svg" width="${W}" height="${H}" viewBox="0 0 ${W} ${H}" role="img" aria-label="Net GEX exposure by strike">${parts.join('')}</svg>`;
    host.style.cursor = z ? 'grab' : '';
    gexExpoView = { lo: lo, hi: hi, padT: padT, padB: padB, H: H };
  }

  // Fill the viewport: the chart's bottom edge tracks the window height
  // (96px allowance for card padding + the footer line), so big screens get
  // the whole ladder instead of a fixed 700px strip.
  function sizeExpo() {
    const host = document.getElementById('gxe-chart');
    if (!host) return;
    const docTop = host.getBoundingClientRect().top + window.scrollY;
    host.style.height = Math.max(480, window.innerHeight - docTop - 96) + 'px';
  }

  gexExpoSeedZoom();
  sizeExpo();
  renderExpo();
  window.addEventListener('resize', function () { sizeExpo(); renderExpo(); });
  window.addEventListener('themechange', function () { setTimeout(renderExpo, 50); });

  // Interactions: wheel zoom / dblclick reset / drag pan, ported from the
  // Overview ladder (same math, pads read from the last render's view).
  (function () {
    const host = document.getElementById('gxe-chart');
    if (!host) return;
    // Crosshair follows the pointer; price is interpolated from the last
    // render's view window, so it reads correctly at ANY point, not just
    // on strike rows. Re-shown after zoom re-renders at the same cursor.
    function xhair(clientY) {
      const svg = host.querySelector('svg');
      const g = svg && svg.querySelector('.gxe-xhair');
      if (!g || !gexExpoView) return;
      const r = svg.getBoundingClientRect();
      const vw = gexExpoView;
      const y = clientY - r.top;
      if (y < vw.padT || y > vw.H - vw.padB) { g.style.display = 'none'; return; }
      const price = vw.hi - (y - vw.padT) / (vw.H - vw.padT - vw.padB) * (vw.hi - vw.lo);
      g.setAttribute('transform', 'translate(0,' + y.toFixed(1) + ')');
      g.querySelector('text').textContent = price.toFixed(2);
      g.style.display = '';
    }
    host.addEventListener('pointermove', function (e) { xhair(e.clientY); });
    host.addEventListener('pointerleave', function () {
      const g = host.querySelector('.gxe-xhair');
      if (g) g.style.display = 'none';
    });
    host.addEventListener('wheel', function (e) {
      if (!gexExpoFit) return;
      e.preventDefault();
      const cur = gexExpoZoom || gexExpoFit;
      const span = cur.hi - cur.lo;
      const fitSpan = gexExpoFit.hi - gexExpoFit.lo;
      let dy = e.deltaY;
      if (e.deltaMode === 1) dy *= 33; else if (e.deltaMode === 2) dy *= 300;
      const newSpan = Math.min(fitSpan, Math.max(fitSpan * 0.02, span * Math.exp(dy * 0.0015)));
      if (newSpan >= fitSpan) {
        if (gexExpoZoom) { gexExpoZoom = null; renderExpo(); xhair(e.clientY); }
        return;
      }
      const svg = host.querySelector('svg');
      const rect = (svg || host).getBoundingClientRect();
      const vw = gexExpoView;
      const pT = vw ? vw.padT : GEX_EXPO_PAD, pB = vw ? vw.padB : GEX_EXPO_PAD;
      const inner = Math.max(1, rect.height - pT - pB);
      const frac = Math.min(1, Math.max(0, (e.clientY - rect.top - pT) / inner));
      const p = cur.hi - frac * span;
      const lo = p - (p - cur.lo) * (newSpan / span);
      gexExpoZoom = { lo: lo, hi: lo + newSpan };
      renderExpo();
      xhair(e.clientY);
    }, { passive: false });
    host.addEventListener('dblclick', function () {
      if (gexExpoZoom) { gexExpoZoom = null; renderExpo(); }
    });

    let panFrom = null;
    host.addEventListener('pointerdown', function (e) {
      if (!gexExpoZoom || e.button !== 0) return;
      panFrom = { y: e.clientY, lo: gexExpoZoom.lo, hi: gexExpoZoom.hi };
      try { host.setPointerCapture(e.pointerId); } catch (err) { /* ignore */ }
      host.style.cursor = 'grabbing';
    });
    host.addEventListener('pointermove', function (e) {
      if (!panFrom || !gexExpoZoom || !gexExpoFit) return;
      const svg = host.querySelector('svg');
      const rect = (svg || host).getBoundingClientRect();
      const vw = gexExpoView;
      const pT = vw ? vw.padT : GEX_EXPO_PAD, pB = vw ? vw.padB : GEX_EXPO_PAD;
      const inner = Math.max(1, rect.height - pT - pB);
      const span = panFrom.hi - panFrom.lo;
      let shift = (e.clientY - panFrom.y) * span / inner;
      shift = Math.min(gexExpoFit.hi - panFrom.hi, Math.max(gexExpoFit.lo - panFrom.lo, shift));
      gexExpoZoom = { lo: panFrom.lo + shift, hi: panFrom.hi + shift };
      renderExpo();
    });
    const panEnd = function () {
      panFrom = null;
      host.style.cursor = gexExpoZoom ? 'grab' : '';
    };
    host.addEventListener('pointerup', panEnd);
    host.addEventListener('pointercancel', panEnd);
  })();

  // Profile buttons + expiry chips. The three profile views ship in the
  // page blob (instant switch); expiry chips are a MULTI-SELECT filter and
  // the bucket seg re-aggregates the grid (engine v0.8.0 ?bucket=) - both
  // fetch from /gex/exposure/data and compose with each other and ?at=,
  // with the state mirrored into the URL so reloads and deep links restore
  // it. Controls highlight optimistically and roll back if the fetch
  // fails; the all-default state restores the page blob without a fetch.
  // Against an older engine only today's chip is live (data-chip-prof
  // fallback) and the bucket seg is not rendered.
  (function () {
    const wrap = document.getElementById('gxe-filters');
    if (!wrap) return;
    const strip = document.getElementById('gxe-expiries');
    const note = document.getElementById('gxe-note');
    const dseg = document.getElementById('gxe-denom-seg');
    const bseg = document.getElementById('gxe-bucket-seg');
    // Per-tuple blob cache: key = at|expiry-set|bucket. Never invalidated -
    // a (moment, filter) pair is immutable upstream, and size is bounded by
    // what a human actually visits (revisits repaint instantly, incl. after
    // toggling a chip mid-scrub). inflightKey enforces a single in-flight
    // fetch; on landing it re-pumps toward the CURRENT desired state, so
    // dragging the scrub never queues a backlog (the Overview pattern).
    const blobCache = new Map();
    let inflightKey = null;
    function tupleKey(at, sel, bkt) { return at + '|' + sel.join(',') + '|' + (bkt || 0); }
    blobCache.set(tupleKey(GEX_EXPO_AT0, [], 0), gexExpoInit);

    function setNote(msg) {
      if (!note) return;
      note.textContent = msg || '';
      note.style.display = msg ? '' : 'none';
    }
    function setText(id, v) {
      const el = document.getElementById(id);
      if (el) el.textContent = v;
    }
    function syncChrome() {
      wrap.querySelectorAll('button').forEach((x) => x.classList.toggle('on', !gexExpoSel.length && x.dataset.prof === gexExpoKey));
      if (strip) {
        strip.querySelectorAll('button[data-chip-exp]').forEach((x) => x.classList.toggle('on', gexExpoSel.indexOf(x.dataset.chipExp) !== -1));
        const legacy = strip.querySelector('button[data-chip-prof]');
        if (legacy) legacy.classList.toggle('on', gexExpoKey === '0dte' || gexExpoKey === '0dte_vol');
      }
      // Denomination readout + toggle: index mode only exists while the
      // active blob carries a ratio (a fetched slice could lose the basis).
      const r = gexExpoData.ratio || 0;
      const idxOn = gexExpoIdxMode && r > 0;
      if (dseg) {
        dseg.style.display = r > 0 ? '' : 'none';
        dseg.querySelectorAll('button').forEach((b) => b.classList.toggle('on', (b.dataset.dn === 'idx') === idxOn));
      }
      setText('gxe-denom', idxOn ? (gexExpoChrome.indexName || 'index') : gexExpoData.denom);
      setText('gxe-asof', gexExpoData.asOfET);
      setText('gxe-nettotal', gexExpoData.netTotal);
      setText('gxe-oidate', gexExpoChrome.oiDate ? ' · OI ' + gexExpoChrome.oiDate : '');
      // Footer + level-note chrome follows the viewed moment.
      setText('gxe-regime', gexExpoChrome.regime ? 'regime ' + gexExpoChrome.regime + ' · ' : '');
      setText('gxe-snap-asof', gexExpoChrome.asOfET);
      setText('gxe-prov', gexExpoChrome.provLine ? ' · ' + gexExpoChrome.provLine : '');
      setText('gxe-stale', gexExpoChrome.stale ? ' · options session closed — showing the last profile' : '');
      const ln = document.getElementById('gxe-levelsnote');
      if (ln) {
        ln.textContent = gexExpoChrome.levelsNote || '';
        ln.style.display = gexExpoChrome.levelsNote ? '' : 'none';
      }
      if (window.gexQuality) gexQuality.render(document.getElementById('gxe-quality'), gexExpoChrome.quality);
      // Bucket seg: active = the width the ACTIVE blob was served at
      // (authoritative bucketIndex, not the optimistic request).
      if (bseg) {
        const wIdx = Math.round(gexExpoData.bucketIndex || 0);
        bseg.querySelectorAll('button').forEach((b) => b.classList.toggle('on', parseInt(b.dataset.bw, 10) === wIdx));
      }
      const n = gexExpoApplied.length;
      setText('gxe-filternote', n ? (n === 1 ? ' · expiry ' + gexExpoApplied[0] + ' only' : ' · ' + n + ' expiries: ' + gexExpoApplied.join(', ')) : '');
    }
    // Rebuild the expiry strip / bucket seg from the CHROME blob - scrub
    // slots change both (different expiry universe, different stored grid).
    function renderExpiryChips() {
      if (!strip || !window.gexChips) return;
      gexChips.render(strip, gexExpoChrome.expiries || [], gexExpoSel, {
        supportsExpiry: !!gexExpoChrome.supportsExpiry,
      });
    }
    function renderBucketSeg() {
      if (!bseg) return;
      const opts = gexExpoChrome.bucketOpts || [];
      const base = gexExpoChrome.bucketBase || 0;
      bseg.textContent = '';
      opts.forEach(function (o) {
        const b = document.createElement('button');
        b.type = 'button';
        b.textContent = String(o.w);
        if (o.ok) {
          b.dataset.bw = String(o.w);
          b.title = 'Aggregate strikes into ' + o.w + '-point index buckets' + (o.w === base ? ' (native grid)' : '');
        } else {
          b.disabled = true;
          b.title = o.w + '-point buckets need a snapshot stored on a compatible finer grid';
        }
        bseg.appendChild(b);
      });
      bseg.style.display = opts.length > 1 && gexExpoChrome.supportsExpiry ? '' : 'none';
    }
    // Carry the viewed moment into every navigation target: tab links and
    // Latest reflect at; the market segment additionally carries the full
    // filter state (the server's QuerySuffix, kept live client-side). With
    // no at the tabs return to the BARE sticky paths - an explicit default
    // link would let a state report wipe stored filters (_gex_tabs.html).
    function syncMoment() {
      const at = gexExpoAt;
      const ov = document.getElementById('gx-tab-overview');
      const ex = document.getElementById('gx-tab-exposure');
      if (ov) ov.href = at ? '/gex/' + GEX_EXPO_MARKET + '?at=' + encodeURIComponent(at) : '/gex';
      if (ex) ex.href = at ? '/gex/exposure/' + GEX_EXPO_MARKET + '?at=' + encodeURIComponent(at) : '/gex/exposure';
      const seg = document.getElementById('gxe-market-seg');
      if (seg) {
        const qs = new URLSearchParams(location.search).toString();
        seg.querySelectorAll('a').forEach((a) => {
          a.href = '/gex/exposure/' + a.textContent.trim() + (qs ? '?' + qs : '');
        });
      }
      const latest = document.getElementById('gxe-latest');
      if (latest) latest.style.display = at ? '' : 'none';
    }
    function syncURL() {
      const sp = new URLSearchParams(location.search);
      if (gexExpoSel.length) sp.set('expiry', gexExpoSel.join(',')); else sp.delete('expiry');
      if (gexExpoBucket) sp.set('bucket', String(gexExpoBucket)); else sp.delete('bucket');
      if (!gexExpoSel.length && gexExpoKey !== 'all') sp.set('view', gexExpoKey); else sp.delete('view');
      if (gexExpoAt) sp.set('at', gexExpoAt); else sp.delete('at');
      const qs = sp.toString();
      history.replaceState(null, '', location.pathname + (qs ? '?' + qs : ''));
      syncMoment();
      reportState();
    }
    // Sticky view: report the current state (debounced, fire-and-forget;
    // CSRF header added by the base fetch patch) so bare /gex/exposure
    // links restore it from any browser. Historical browsing (?at=) never
    // reports - it must not clobber the saved live view.
    let reportT = null;
    function reportState() {
      if (new URLSearchParams(location.search).get('at')) return;
      clearTimeout(reportT);
      reportT = setTimeout(function () {
        fetch('/gex/viewstate', { method: 'POST', body: new URLSearchParams({
          page: 'gex_exposure',
          market: GEX_EXPO_MARKET,
          expiry: gexExpoSel.join(','),
          bucket: gexExpoBucket ? String(gexExpoBucket) : '',
          view: !gexExpoSel.length && gexExpoKey !== 'all' ? gexExpoKey : '',
        }) }).catch(function () { /* best effort */ });
      }, 600);
    }
    function carryZoom() {
      const p = gexExpoProfile();
      if (p && p.strikes.length && gexExpoZoom) {
        const dv = gexExpoDiv();
        const flo = p.strikes[0] / dv, fhi = p.strikes[p.strikes.length - 1] / dv;
        if (gexExpoZoom.hi < flo || gexExpoZoom.lo > fhi) gexExpoSeedZoom();
      }
    }
    // The degraded/levels note a moment-addressed blob may carry.
    function blobNote(blob) {
      const parts = [];
      const d = blob.degraded || '';
      if (d.indexOf('expiry') !== -1) parts.push('per-expiry data unavailable at this moment — showing the whole book');
      if (d.indexOf('bucket') !== -1) parts.push('requested bucket width unavailable at this moment — showing the served grid');
      return parts.join(' · ');
    }
    // Apply a landed blob for tuple t. The bookkeeping records the REQUEST
    // the blob answers (matching the cache key), so a fallback-degraded
    // slot keeps the selection retained - the note says what was dropped.
    function applyTuple(blob, t) {
      if (blob.empty) {
        setNote(blob.error || 'no data at this moment');
        return;
      }
      const denomFlip = blob.denom !== gexExpoData.denom;
      gexExpoData = blob;
      gexExpoApplied = t.sel.slice();
      gexExpoAppliedBucket = t.bkt;
      gexExpoAppliedAt = t.at;
      // Moment-addressed blobs carry their own chrome; live blobs keep the
      // page-load chrome (their fetches ship no levels by design).
      const chrome = t.at ? blob : gexExpoInit;
      if (chrome !== gexExpoChrome) {
        gexExpoChrome = chrome;
        renderExpiryChips();
        renderBucketSeg();
      }
      if (t.sel.length) gexExpoKey = 'all'; // filtered = blend slice only
      else if (!blob.profiles[gexExpoKey]) gexExpoKey = 'all';
      setNote(blobNote(blob));
      // A held zoom survives the swap unless the denomination flipped
      // (futures <-> index across a basis boundary) - prices would be on a
      // different scale entirely; carryZoom handles the fully-off-book case.
      if (denomFlip) gexExpoSeedZoom(); else carryZoom();
      syncChrome();
      renderExpo();
    }
    // Fetch toward the CURRENT desired tuple: serve from cache, or run the
    // single in-flight fetch and chase whatever is desired when it lands.
    function pump() {
      if (inflightKey) return; // finish() re-pumps
      const t = { at: gexExpoAt, sel: gexExpoSel.slice(), bkt: gexExpoBucket };
      const key = tupleKey(t.at, t.sel, t.bkt);
      if (key === tupleKey(gexExpoAppliedAt, gexExpoApplied, gexExpoAppliedBucket)) return;
      const hit = blobCache.get(key);
      if (hit) { applyTuple(hit, t); return; }
      if (!t.at) {
        const what = [];
        if (t.sel.length) what.push(t.sel.join(' + ') + ' slice');
        if (t.bkt) what.push(t.bkt + '-pt buckets');
        if (what.length) setNote('loading ' + what.join(', ') + '…');
      }
      inflightKey = key;
      const qp = [];
      if (t.sel.length) qp.push('expiry=' + encodeURIComponent(t.sel.join(',')));
      if (t.bkt) qp.push('bucket=' + t.bkt);
      // Moment fetches degrade server-side (fallback=1) instead of 4xxing:
      // a scrub slot must always paint something.
      if (t.at) { qp.push('at=' + encodeURIComponent(t.at)); qp.push('fallback=1'); }
      fetch('/gex/exposure/data/' + GEX_EXPO_MARKET + (qp.length ? '?' + qp.join('&') : ''))
        .then((r) => r.json().then((j) => ({ ok: r.ok, status: r.status, j: j })))
        .then((res) => finish(t, key, res))
        .catch(() => finish(t, key, null));
    }
    function finish(t, key, res) {
      inflightKey = null;
      if (res && res.ok && res.j && res.j.profiles) blobCache.set(key, res.j);
      else if (res && t.at && res.status === 404) blobCache.set(key, { empty: true, error: res.j && res.j.error });
      // (other failures are transient - not cached)
      if (tupleKey(gexExpoAt, gexExpoSel, gexExpoBucket) !== key) { pump(); return; } // superseded: chase
      const hit = blobCache.get(key);
      if (hit) { applyTuple(hit, t); return; }
      setNote(res && res.j && res.j.error ? res.j.error : 'fetch failed');
      if (!t.at) {
        // Live filter change failed: roll back the optimistic controls to
        // the state the rendered blob belongs to.
        gexExpoSel = gexExpoApplied.slice();
        gexExpoBucket = gexExpoAppliedBucket;
        syncURL();
        syncChrome();
      }
    }
    // Bring the rendered blob in line with the desired (at, sel, bucket)
    // tuple: no-op re-render when the blob already matches (profile
    // switches, scrubbing back onto the applied slot), pump otherwise.
    function reconcile() {
      if (tupleKey(gexExpoAt, gexExpoSel, gexExpoBucket) === tupleKey(gexExpoAppliedAt, gexExpoApplied, gexExpoAppliedBucket)) {
        if (!gexExpoData.profiles[gexExpoKey]) gexExpoKey = 'all';
        syncURL(); syncChrome(); carryZoom(); renderExpo();
        return;
      }
      syncURL();
      syncChrome(); // optimistic highlight before the fetch lands
      pump();
    }
    function selectProfile(key) {
      // Guard against the CHROME's profile set (the viewed moment's whole
      // book): the active blob may be a filtered slice that only carries
      // "all", but clearing the filter below restores the full set.
      if (!(gexExpoChrome.profiles && gexExpoChrome.profiles[key])) return;
      gexExpoSel = [];
      gexExpoKey = key;
      reconcile();
    }
    function toggleExpiry(date) {
      const i = gexExpoSel.indexOf(date);
      if (i === -1) {
        // Keep date order so the URL and note read naturally.
        gexExpoSel.push(date);
        gexExpoSel.sort();
      } else {
        gexExpoSel.splice(i, 1);
      }
      reconcile();
    }
    function selectBucket(w) {
      // "Native" is the CURRENT chrome's stored grid (it differs across the
      // v0.8.0 boundary while scrubbing): clicking it means back-to-default.
      gexExpoBucket = w === (gexExpoChrome.bucketBase || 0) ? 0 : w;
      reconcile();
    }

    wrap.addEventListener('click', function (e) {
      const b = e.target.closest('button[data-prof]');
      if (b) selectProfile(b.dataset.prof);
    });
    // All chip handling is DELEGATED to the strip container: scrub slots
    // rebuild the chips, so direct listeners would go stale.
    if (strip) strip.addEventListener('click', function (e) {
      const b = e.target.closest('button[data-chip-exp]');
      if (b) { toggleExpiry(b.dataset.chipExp); return; }
      const lp = e.target.closest('button[data-chip-prof]');
      if (lp) {
        const key = lp.dataset.chipProf;
        selectProfile(gexExpoKey === key ? 'all' : key);
      }
    });
    // FUT <-> index toggle: pure display-unit change - the zoom window
    // converts along so the viewed slice of the book stays put.
    if (dseg) dseg.addEventListener('click', function (e) {
      const b = e.target.closest('button[data-dn]');
      if (!b) return;
      const want = b.dataset.dn === 'idx';
      if (want === gexExpoIdxMode) return;
      const dOld = gexExpoDiv();
      gexExpoIdxMode = want;
      try { localStorage.setItem('gxeDenomIdx', want ? '1' : '0'); } catch (err) { /* private mode */ }
      const dNew = gexExpoDiv();
      if (gexExpoZoom && dOld !== dNew) {
        gexExpoZoom = { lo: gexExpoZoom.lo * dOld / dNew, hi: gexExpoZoom.hi * dOld / dNew };
      }
      syncChrome(); renderExpo();
    });
    // Bucket width seg: fetches the re-aggregated book (composes with the
    // expiry filter and ?at=); the native-grid button returns to default.
    if (bseg) bseg.addEventListener('click', function (e) {
      const b = e.target.closest('button[data-bw]');
      if (b) selectBucket(parseInt(b.dataset.bw, 10));
    });
    syncChrome(); // reflect a persisted index-mode choice on load

    // Deep link / reload restore: ?expiry= (comma-separated) and ?bucket=
    // re-run the combined fetch on init - expiries only for dates the strip
    // offers, buckets only for widths the seg offers.
    if (gexExpoInit.supportsExpiry) {
      const spInit = new URLSearchParams(location.search);
      if (strip) {
        const want = (spInit.get('expiry') || '')
          .split(',')
          .map((d) => d.trim().replace(/[^0-9-]/g, ''))
          .filter((d) => d && strip.querySelector('button[data-chip-exp="' + d + '"]'));
        gexExpoSel = Array.from(new Set(want)).sort();
      }
      const wb = parseInt(spInit.get('bucket') || '0', 10);
      if (wb > 0 && wb !== (gexExpoInit.bucketBase || 0) && bseg && bseg.querySelector('button[data-bw="' + wb + '"]')) {
        gexExpoBucket = wb;
      }
      // ?view= restores the profile buttons (ignored under an expiry
      // filter, which forces the blend slice).
      const wv = (spInit.get('view') || '').replace(/[^a-z0-9_]/g, '');
      if (!gexExpoSel.length && wv && wv !== 'all' && gexExpoInit.profiles[wv]) {
        gexExpoKey = wv;
      }
      if (gexExpoSel.length || gexExpoBucket || gexExpoKey !== 'all') {
        reconcile();
      }
    }

    // Time scrub over the shared session grid (slot mechanics mirror
    // gex.html: per-slot cache via the tuple pipeline, single in-flight
    // fetch chasing the latest slot, +120s fetch buffer). Retention is
    // free here - the desired tuple keeps sel/bucket/view, only the
    // moment changes per slot; the zoom window rides through applyTuple.
    (function () {
      const grid = GEX_EXPO_PAGE.grid || [];
      const slider = document.getElementById('gxe-scrub');
      const when = document.getElementById('gxe-scrub-when');
      if (!slider || grid.length < 2) return;
      let pos = GEX_EXPO_PAGE.gridPos;
      slider.min = 0;
      slider.max = grid.length - 1;
      slider.value = pos >= 0 ? pos : 0;
      const fmtET = new Intl.DateTimeFormat('en-US', {
        timeZone: 'America/New_York',
        month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false,
      });
      function setSlot(ts) { when.textContent = fmtET.format(new Date(ts * 1000)) + ' ET'; }
      if (pos >= 0) setSlot(grid[pos]);
      slider.addEventListener('input', function () {
        pos = +slider.value;
        const ts = grid[pos];
        setSlot(ts);
        if (pos === grid.length - 1) {
          // The max slot IS the live view. A page that loaded historical
          // has no live chrome to restore - navigate into it instead.
          if (GEX_EXPO_AT0) { location.href = '/gex/exposure/' + GEX_EXPO_MARKET; return; }
          gexExpoAt = '';
        } else {
          // +120s: snapshots land a few seconds AFTER their grid point, so
          // querying the exact slot time would at-or-before onto the
          // previous snapshot. The buffer stays inside the 5-minute step.
          gexExpoAt = String(ts + 120);
        }
        reconcile();
      });
      // Arrow keys scrub slot-by-slot from anywhere on the page (same
      // guards as the Overview: not while typing, no modifiers, and not
      // when the slider itself has focus - native handling steps it).
      document.addEventListener('keydown', function (e) {
        if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
        if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
        const t = e.target;
        if (t === slider) return;
        if (t && (t.tagName === 'INPUT' || t.tagName === 'TEXTAREA' || t.tagName === 'SELECT' || t.isContentEditable)) return;
        const cur = +slider.value;
        const next = Math.max(0, Math.min(grid.length - 1, cur + (e.key === 'ArrowRight' ? 1 : -1)));
        if (next === cur) return;
        e.preventDefault();
        slider.value = next;
        slider.dispatchEvent(new Event('input'));
      });
    })();

    reportState(); // plain loads (market switch, first visit) stick too
  })();

  // Live self-reload on the snapshot cadence (slower once the session is
  // closed) - but never yank a scrub through history: reload only while
  // the URL carries no ?at= and the slider (when present) is parked at
  // the live slot.
  (function schedule() {
    setTimeout(function () {
      const s = document.getElementById('gxe-scrub');
      const live = !new URLSearchParams(location.search).get('at');
      if (live && (!s || +s.value === +s.max)) { location.reload(); return; }
      schedule();
    }, gexExpoChrome.stale ? 900000 : 300000);
  })();
