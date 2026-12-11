// gex-history.js - the net GEX history chart on the Gamma Overview tab
// (engine update 013). Reads the market from the page's JSON island, fetches
// /gex/history/{market}?range= and draws one uPlot line: stored rows, the
// live repriced value as the last point, degraded rows hollowed out, a zero
// line, session boundaries and the engine's break markers. An engine without
// the endpoint answers 404 and the card stays hidden - the page never waits
// for this chart, and there is no per-point snapshot fallback.
(function () {
  'use strict';
  var island = document.getElementById('gex-page-data');
  var card = document.getElementById('gx-history-card');
  var host = document.getElementById('gx-history');
  if (!island || !card || !host || !window.uPlot || !window.uplotHelpers) return;
  var market = (JSON.parse(island.textContent) || {}).market || 'ES';
  var note = document.getElementById('gx-history-note');
  var when = document.getElementById('gx-history-when');
  var seg = document.getElementById('gx-history-seg');
  var RANGES = ['today', '5', '20', '60', '120', '250', 'all'];
  var KEY = 'tj-gex-history-range';
  var range = '5';
  try { var saved = localStorage.getItem(KEY); if (RANGES.indexOf(saved) >= 0) range = saved; } catch (e) { /* private mode */ }

  var cache = {};   // range -> payload
  var seq = 0;      // the fetch whose answer still matters
  var data = null;  // the drawn payload
  var chart = null;

  var NY = 'America/New_York';
  var fmtDay = new Intl.DateTimeFormat('en-US', { timeZone: NY, month: 'short', day: 'numeric' });
  var fmtDayYear = new Intl.DateTimeFormat('en-US', { timeZone: NY, month: 'short', day: 'numeric', year: 'numeric' });
  var fmtMin = new Intl.DateTimeFormat('en-US', { timeZone: NY, month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false });
  var fmtClock = new Intl.DateTimeFormat('en-US', { timeZone: NY, hour: '2-digit', minute: '2-digit', hour12: false });
  function fmtB(v) {
    if (v == null || isNaN(v)) return '—';
    var a = Math.abs(v);
    if (a >= 1e9) return (v / 1e9).toFixed(2) + 'B';
    if (a >= 1e6) return (v / 1e6).toFixed(0) + 'M';
    return v.toFixed(0);
  }
  function tickB(v) {
    var a = Math.abs(v);
    if (a >= 1e9) return (v / 1e9).toFixed(a >= 1e10 ? 0 : 1) + 'B';
    if (a >= 1e6) return (v / 1e6).toFixed(0) + 'M';
    return v === 0 ? '0' : v.toFixed(0);
  }
  // Spans over about a year label their days with the year.
  function longSpan() {
    var pts = data && data.points;
    return !!(pts && pts.length > 1 && pts[pts.length - 1].t - pts[0].t > 300 * 86400);
  }
  function dayFmt() { return longSpan() ? fmtDayYear : fmtDay; }
  function sessionDay(s) {
    // "2026-12-10" -> "Dec 10", formatted from noon UTC so the date never
    // slips a day in either direction of New York.
    return dayFmt().format(new Date(s + 'T12:00:00Z'));
  }

  function syncSeg() {
    if (!seg) return;
    seg.querySelectorAll('button[data-range]').forEach(function (b) {
      b.classList.toggle('on', b.dataset.range === range);
    });
  }

  function breakNote() {
    if (!data || !data.breaks || !data.breaks.length) return '';
    return data.breaks.map(function (b) {
      return 'break before ' + sessionDay(b.s) + ': ' + b.reason;
    }).join(' · ');
  }

  function describe() {
    if (!data) return;
    var pts = data.points || [];
    var txt = '';
    if (pts.length) {
      var first = pts[0].s, last = pts[pts.length - 1].s;
      txt = data.sessions === 1 || first === last
        ? '· ' + sessionDay(first)
        : '· ' + data.sessions + ' sessions · ' + sessionDay(first) + ' – ' + sessionDay(last);
      if (data.step === 'session') txt += ' · one point per session';
    }
    if (when) when.textContent = txt;
    if (note) { note.textContent = breakNote(); note.style.color = ''; }
  }

  // The x scale is ordinal (distr 2): every point gets the same width, so
  // overnight gaps do not swallow the session and sessions line up at equal
  // widths on the 5-session view. Values stay unix seconds for the labels,
  // but uPlot positions an ordinal scale by INDEX: valToPos takes i, not t.
  function build() {
    if (chart) { chart.destroy(); chart = null; }
    if (!data || !data.points || data.points.length < 2) {
      host.innerHTML = '<div class="muted" style="padding: 16px 0;">' + (data && data.points && data.points.length ? 'One stored row only - nothing to draw as a line yet.' : 'No stored rows in this range.') + '</div>';
      return;
    }
    host.innerHTML = '';
    var c = uplotHelpers.colors();
    var cs = getComputedStyle(document.documentElement);
    var bg = cs.getPropertyValue('--bg').trim() || '#fff';
    var breakColor = cs.getPropertyValue('--group').trim() || '#7c3aed';
    var pts = data.points;
    var xs = pts.map(function (p) { return p.t; });
    var ys = pts.map(function (p) { return p.v; });
    var degraded = pts.map(function (p) { return p.d ? p.v : null; });
    var live = pts.map(function (p) { return p.live ? p.v : null; });
    var grid = data.step !== 'session';
    var breakAt = {};
    (data.breaks || []).forEach(function (b) { if (b.t) breakAt[b.t] = b; });
    var labelOf = function (t, i) {
      var p = pts[i];
      if (p && p.live) return 'now · ' + fmtClock.format(new Date(t * 1000)) + ' ET';
      return (grid ? fmtMin.format(new Date(t * 1000)) + ' ET' : dayFmt().format(new Date(t * 1000)));
    };

    function drawMarks(u) {
      var ctx = u.ctx;
      var dpr = window.devicePixelRatio || 1;
      var top = u.bbox.top, bottom = u.bbox.top + u.bbox.height;
      var left = u.bbox.left, right = u.bbox.left + u.bbox.width;
      ctx.save();
      ctx.lineWidth = dpr;
      // Zero line: the regime boundary of the whole book.
      var y0 = u.valToPos(0, 'y', true);
      if (y0 >= top && y0 <= bottom) {
        ctx.strokeStyle = c.label;
        ctx.setLineDash([4 * dpr, 4 * dpr]);
        ctx.beginPath(); ctx.moveTo(left, y0); ctx.lineTo(right, y0); ctx.stroke();
      }
      // Session boundaries on the grid views; break markers on every view.
      ctx.font = (10 * dpr) + 'px system-ui, sans-serif';
      ctx.textAlign = 'left';
      ctx.textBaseline = 'alphabetic';
      for (var i = 0; i < pts.length; i++) {
        var x = u.valToPos(i, 'x', true);
        if (x < left || x > right) continue;
        var brk = breakAt[xs[i]];
        if (brk) {
          ctx.strokeStyle = breakColor;
          ctx.setLineDash([6 * dpr, 4 * dpr]);
          ctx.beginPath(); ctx.moveTo(x, top); ctx.lineTo(x, bottom); ctx.stroke();
          ctx.fillStyle = breakColor;
          ctx.fillText('break', x + 3 * dpr, top - 6 * dpr);
        } else if (grid && i > 0 && pts[i].s !== pts[i - 1].s && !pts[i].live) {
          ctx.strokeStyle = c.grid;
          ctx.setLineDash([]);
          ctx.beginPath(); ctx.moveTo(x, top); ctx.lineTo(x, bottom); ctx.stroke();
        }
      }
      // The live value, labelled at the right edge.
      var n = pts.length - 1;
      if (pts[n].live) {
        var lx = u.valToPos(n, 'x', true), ly = u.valToPos(ys[n], 'y', true);
        if (lx >= left && lx <= right) {
          ctx.setLineDash([]);
          ctx.font = 'bold ' + (11 * dpr) + 'px system-ui, sans-serif';
          var text = fmtB(ys[n]);
          var w = ctx.measureText(text).width;
          var tx = Math.min(lx + 8 * dpr, right - w);
          var ty = Math.max(top + 11 * dpr, Math.min(bottom - 2 * dpr, ly - 6 * dpr));
          ctx.fillStyle = c.accent;
          ctx.fillText(text, tx, ty);
        }
      }
      ctx.restore();
    }

    function onCursor(u) {
      if (!note) return;
      var idx = u.cursor.idx;
      if (idx == null) { note.textContent = breakNote(); note.style.color = ''; return; }
      // Hovering within two points of a marker shows that break's reason.
      for (var d = 0; d <= 2; d++) {
        var b = breakAt[xs[idx + d]] || breakAt[xs[idx - d]];
        if (b) { note.textContent = 'break before ' + sessionDay(b.s) + ': ' + b.reason; note.style.color = breakColor; return; }
      }
      var p = pts[idx];
      var tag = p.d ? ' · degraded row' : (p.k && p.k !== 'measured' ? ' · ' + p.k + (p.vendor ? ' from ' + p.vendor : '') : '');
      note.textContent = labelOf(xs[idx], idx) + ' · ' + fmtB(p.v) + tag;
      note.style.color = '';
    }

    chart = new uPlot({
      width: host.clientWidth,
      height: Math.max(120, host.clientHeight - 30), /* the legend renders below the plot inside the host */
      scales: { x: { time: false, distr: 2 } },
      cursor: { y: false },
      padding: [18, 44, null, null], /* room for the last x label and the live value */
      series: [
        { label: 'When', value: function (u, v, si, i) { return i == null || !pts[i] ? '—' : labelOf(xs[i], i); } },
        {
          label: 'Net GEX', stroke: c.accent, fill: uplotHelpers.rgba(c.accent, 0.10), width: 1.6,
          points: { show: false },
          value: function (u, v) { return fmtB(v); },
        },
        {
          label: 'Degraded', stroke: c.label, width: 1,
          paths: function () { return null; },
          points: { show: true, size: 6, width: 1, stroke: c.label, fill: bg },
          value: function (u, v) { return v == null ? '—' : fmtB(v); },
        },
        {
          label: 'Now', stroke: c.accent, width: 1,
          paths: function () { return null; },
          points: { show: true, size: 7, width: 1, stroke: c.accent, fill: c.accent },
          value: function (u, v) { return v == null ? '—' : fmtB(v); },
        },
      ],
      axes: [
        {
          stroke: c.label, grid: { stroke: c.grid, width: 1 }, space: 90,
          values: function (u, splits) {
            return splits.map(function (v) {
              var d = new Date(v * 1000);
              return grid ? fmtMin.format(d) : dayFmt().format(d);
            });
          },
        },
        {
          stroke: c.label, grid: { stroke: c.grid, width: 1 }, size: 64,
          values: function (u, splits) { return splits.map(tickB); },
        },
      ],
      hooks: { draw: [drawMarks], setCursor: [onCursor] },
    }, [xs, ys, degraded, live], host);
  }

  function apply(payload) {
    data = payload;
    card.style.display = '';
    describe();
    build();
  }

  function load() {
    syncSeg();
    if (cache[range]) { apply(cache[range]); return; }
    var mine = ++seq;
    fetch('/gex/history/' + encodeURIComponent(market) + '?range=' + range, { headers: { Accept: 'application/json' } })
      .then(function (r) {
        if (r.status === 404) return null; // no endpoint on this engine: the card stays hidden
        if (!r.ok) throw new Error('history ' + r.status);
        return r.json();
      })
      .then(function (p) {
        if (mine !== seq) return;
        if (!p) { card.style.display = 'none'; return; }
        cache[range] = p;
        apply(p);
      })
      .catch(function (err) {
        if (mine !== seq) return;
        if (data) { if (note) { note.textContent = 'history fetch failed: ' + err.message; } }
      });
  }

  if (seg) seg.addEventListener('click', function (e) {
    var b = e.target.closest('button[data-range]');
    if (!b || b.dataset.range === range) return;
    range = b.dataset.range;
    try { localStorage.setItem(KEY, range); } catch (e2) { /* ignore */ }
    load();
  });

  uplotHelpers.rebuildKey('gex-history', build);
  load();
})();
